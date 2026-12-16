package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type rolloutWarning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (w *rolloutWorkload) warn(code, message string) {
	w.Warnings = append(w.Warnings, rolloutWarning{code, message})
}

func integer(value any) *int {
	var n int64
	switch number := value.(type) {
	case json.Number:
		var err error
		n, err = number.Int64()
		if err != nil {
			return nil
		}
	case int64: // Kubernetes unstructured objects use int64 for integers.
		n = number
	default:
		return nil
	}
	if n < 0 || n > 1<<31-1 {
		return nil
	}
	count := int(n)
	return &count
}

func (w *rolloutWorkload) describeStrategy(object any) {
	if w.Kind != "DaemonSet" {
		w.Replicas = integer(field(object, "spec", "replicas"))
	}
	if w.Kind != "Deployment" && field(object, "spec", "updateStrategy", "type") == "OnDelete" {
		w.Strategy = "OnDelete"
		return
	}
	w.Strategy = "RollingUpdate"
	if w.Kind == "DaemonSet" {
		w.MaxSurge = rolloutLimit(field(object, "spec", "updateStrategy", "rollingUpdate", "maxSurge"), "0")
		w.MaxUnavailable = rolloutLimit(field(object, "spec", "updateStrategy", "rollingUpdate", "maxUnavailable"), "1")
	}
	if w.Kind == "StatefulSet" {
		w.Partition = integer(field(object, "spec", "updateStrategy", "rollingUpdate", "partition"))
	}
	if w.Kind == "Deployment" {
		if field(object, "spec", "strategy", "type") == "Recreate" {
			w.Strategy = "Recreate"
			return
		}
		w.MaxSurge = rolloutLimit(field(object, "spec", "strategy", "rollingUpdate", "maxSurge"), "25%")
		w.MaxUnavailable = rolloutLimit(field(object, "spec", "strategy", "rollingUpdate", "maxUnavailable"), "25%")
	}
}

func (w rolloutWorkload) partitionHoldsAllPods() bool {
	return w.Kind == "StatefulSet" && w.Partition != nil && w.Replicas != nil && *w.Partition >= *w.Replicas
}

func (w *rolloutWorkload) checkDowntime() {
	if w.Replicas != nil && *w.Replicas == 0 {
		return
	}
	if w.Strategy == "Recreate" {
		w.warn("downtime-recreate", "Downtime expected: the Recreate strategy stops every old pod first.")
		return
	}
	if w.Replicas == nil {
		return
	}
	if w.Kind == "StatefulSet" {
		if *w.Replicas == 1 {
			w.warn("downtime-statefulset", "Downtime expected: a single-replica StatefulSet stops its pod before it recreates it.")
		}
		return
	}
	if _, unavailable := w.deploymentLimits(); unavailable >= int64(*w.Replicas) {
		w.warn("downtime-unavailable", fmt.Sprintf("Downtime expected: maxUnavailable (%d) is at least the replica count (%d).", unavailable, *w.Replicas))
	}
}

func rolloutLimit(value any, fallback string) string {
	if count := integer(value); count != nil {
		return strconv.Itoa(*count)
	}
	if percent, ok := value.(string); ok {
		if number, ok := strings.CutSuffix(percent, "%"); ok {
			if _, err := strconv.ParseUint(number, 10, 31); err == nil {
				return percent
			}
		}
	}
	return fallback
}

func resolveLimit(value string, replicas int, roundUp bool) int64 {
	number, percent := strings.CutSuffix(value, "%")
	count, _ := strconv.ParseInt(number, 10, 32)
	if !percent {
		return count
	}
	scaled := count * int64(replicas)
	if roundUp {
		scaled += 99
	}
	return scaled / 100
}

func (w rolloutWorkload) deploymentLimits() (surge, unavailable int64) {
	surge = resolveLimit(w.MaxSurge, *w.Replicas, true)
	unavailable = resolveLimit(w.MaxUnavailable, *w.Replicas, false)
	if surge == 0 && unavailable == 0 {
		unavailable = 1
	}
	return surge, unavailable
}
