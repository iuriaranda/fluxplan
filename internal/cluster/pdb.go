package cluster

import (
	"context"
	"errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ZeroDisruptionBudgets lists names with an explicit zero in live status.
// An empty namespace would make the dynamic client list across the cluster.
func (c *Client) ZeroDisruptionBudgets(ctx context.Context, namespace string) ([]string, error) {
	if namespace == "" {
		return nil, errors.New("missing PodDisruptionBudget namespace")
	}
	dyn, err := c.dynamicClient()
	if err != nil {
		return nil, err
	}
	budgets := dyn.Resource(schema.GroupVersionResource{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets"}).Namespace(namespace)
	var names []string
	opts := metav1.ListOptions{Limit: 100}
	for {
		page, err := budgets.List(ctx, opts)
		if err != nil {
			return nil, err
		}
		for _, item := range page.Items {
			allowed, found, err := unstructured.NestedInt64(item.Object, "status", "disruptionsAllowed")
			if err != nil {
				return nil, err
			}
			if found && allowed == 0 {
				names = append(names, item.GetName())
			}
		}
		opts.Continue = page.GetContinue()
		if opts.Continue == "" {
			return names, nil
		}
	}
}
