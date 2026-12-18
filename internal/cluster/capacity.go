package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"

	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	storage "k8s.io/api/storage/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CapacitySnapshot contains the live inputs to the placement estimate.
type CapacitySnapshot struct {
	Nodes []core.Node
	Pods  []core.Pod
	Jobs  []batch.Job

	// Storage objects are read only when CapacityNeeds.Storage is set.
	PersistentVolumeClaims []core.PersistentVolumeClaim
	PersistentVolumes      []core.PersistentVolume
	StorageClasses         []storage.StorageClass
	CSIStorageCapacities   []storage.CSIStorageCapacity
}

// CapacityNeeds selects the optional reads of Capacity.
type CapacityNeeds struct {
	// Jobs lists Job owners, to project CronJobs.
	Jobs bool
	// Storage lists claims, volumes, classes and CSI storage capacity.
	Storage bool
}

func capacityList[T any](ctx context.Context, c *Client, path string) ([]T, error) {
	var items []T
	query := url.Values{"limit": {"100"}}
	remaining := int64(128 << 20)
	for pages := 0; pages < 1000; pages++ {
		resp, result := c.get(ctx, path, query.Encode())
		if result.Kind != Reachable {
			return nil, &ListError{Kind: result.Kind, Reason: fmt.Sprintf("list %s: %s", path, result.Reason)}
		}
		var page struct {
			Metadata metav1.ListMeta
			Items    []T
		}
		body := &countingReader{r: io.LimitReader(resp.Body, min(64<<20, remaining+1))}
		err := json.NewDecoder(body).Decode(&page)
		remaining -= body.n
		_ = resp.Body.Close()
		if remaining < 0 {
			return nil, fmt.Errorf("%s list is too large", path)
		}
		if err != nil || page.Items == nil {
			return nil, fmt.Errorf("could not read %s", path)
		}
		items = append(items, page.Items...)
		if page.Metadata.Continue == "" {
			return items, nil
		}
		query.Set("continue", page.Metadata.Continue)
	}
	return nil, fmt.Errorf("%s list has too many pages", path)
}

// Capacity lists nodes and pods, plus Job owners when projecting CronJobs and
// the storage objects when a claim changes.
func (c *Client) Capacity(ctx context.Context, needs CapacityNeeds) (CapacitySnapshot, error) {
	var s CapacitySnapshot
	var err error
	if s.Nodes, err = capacityList[core.Node](ctx, c, "/api/v1/nodes"); err == nil {
		s.Pods, err = capacityList[core.Pod](ctx, c, "/api/v1/pods")
	}
	if err == nil && needs.Jobs {
		s.Jobs, err = capacityList[batch.Job](ctx, c, "/apis/batch/v1/jobs")
	}
	if err == nil && needs.Storage {
		if s.PersistentVolumeClaims, err = capacityList[core.PersistentVolumeClaim](ctx, c, "/api/v1/persistentvolumeclaims"); err == nil {
			s.PersistentVolumes, err = capacityList[core.PersistentVolume](ctx, c, "/api/v1/persistentvolumes")
		}
		if err == nil {
			s.StorageClasses, err = capacityList[storage.StorageClass](ctx, c, "/apis/storage.k8s.io/v1/storageclasses")
		}
		if err == nil {
			s.CSIStorageCapacities, err = capacityList[storage.CSIStorageCapacity](ctx, c, "/apis/storage.k8s.io/v1/csistoragecapacities")
		}
	}
	return s, err
}
