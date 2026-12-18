package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"

	batch "k8s.io/api/batch/v1"
	core "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CapacitySnapshot contains the live inputs to the placement estimate.
type CapacitySnapshot struct {
	Nodes []core.Node
	Pods  []core.Pod
	Jobs  []batch.Job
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

// Capacity lists nodes and pods, plus Job owners when projecting CronJobs.
func (c *Client) Capacity(ctx context.Context, jobs bool) (CapacitySnapshot, error) {
	var s CapacitySnapshot
	var err error
	if s.Nodes, err = capacityList[core.Node](ctx, c, "/api/v1/nodes"); err == nil {
		s.Pods, err = capacityList[core.Pod](ctx, c, "/api/v1/pods")
	}
	if err == nil && jobs {
		s.Jobs, err = capacityList[batch.Job](ctx, c, "/apis/batch/v1/jobs")
	}
	return s, err
}
