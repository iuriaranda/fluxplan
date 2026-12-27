package cluster

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
)

// Dry-run applies are many small requests, so the default client rate limit
// of 5 requests per second would dominate a large render.
const (
	readQPS   = 50
	readBurst = 100
)

// ErrNoSuchKind identifies an object whose kind the cluster does not serve.
var ErrNoSuchKind = errors.New("the cluster does not serve this kind")

type versionResources struct {
	resources map[string]metav1.APIResource
	err       error
}

// Get reads the live object for obj. A missing object is reported as an error
// for which IsNotFound is true.
func (c *Client) Get(ctx context.Context, obj *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	resource, err := c.resourceFor(obj)
	if err != nil {
		return nil, err
	}
	return resource.Get(ctx, obj.GetName(), metav1.GetOptions{})
}

// DryRunApply sends obj as a server-side apply dry run and returns the object
// the server would store. It forces the apply, so a field that another field
// manager owns, such as spec.replicas under a HorizontalPodAutoscaler, takes
// the rendered value instead of causing a conflict. The transport guard
// refuses any request that is not a dry run.
func (c *Client) DryRunApply(ctx context.Context, obj *unstructured.Unstructured, manager string) (*unstructured.Unstructured, error) {
	resource, err := c.resourceFor(obj)
	if err != nil {
		return nil, err
	}
	return resource.Apply(ctx, obj.GetName(), obj, metav1.ApplyOptions{
		FieldManager: manager,
		Force:        true,
		DryRun:       []string{metav1.DryRunAll},
	})
}

// IsClusterScoped reports whether discovery confirms the resource is cluster-scoped.
func (c *Client) IsClusterScoped(gvk schema.GroupVersionKind) bool {
	resource, err := c.lookup(gvk)
	return err == nil && !resource.Namespaced
}

func (c *Client) resourceFor(obj *unstructured.Unstructured) (dynamic.ResourceInterface, error) {
	gvk := obj.GroupVersionKind()
	dyn, err := c.dynamicClient()
	if err != nil {
		return nil, err
	}
	found, err := c.lookup(gvk)
	if err != nil {
		return nil, err
	}
	resource := dyn.Resource(schema.GroupVersionResource{Group: gvk.Group, Version: gvk.Version, Resource: found.Name})
	if !found.Namespaced {
		return resource, nil
	}
	namespace := obj.GetNamespace()
	if namespace == "" {
		namespace = metav1.NamespaceDefault
	}
	return resource.Namespace(namespace), nil
}

func (c *Client) dynamicClient() (dynamic.Interface, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dynamic == nil {
		client, err := dynamic.NewForConfigAndClient(c.config, c.http)
		if err != nil {
			return nil, ErrKubeconfig
		}
		c.dynamic = client
	}
	return c.dynamic, nil
}

func (c *Client) lookup(gvk schema.GroupVersionKind) (metav1.APIResource, error) {
	gv := gvk.GroupVersion().String()
	c.mu.Lock()
	cached, ok := c.versions[gv]
	c.mu.Unlock()
	if !ok {
		cached = c.discover(gvk.GroupVersion())
		if cached.err == nil || apierrors.IsNotFound(cached.err) {
			c.mu.Lock()
			c.versions[gv] = cached
			c.mu.Unlock()
		}
	}
	if cached.err != nil {
		if apierrors.IsNotFound(cached.err) {
			return metav1.APIResource{}, ErrNoSuchKind
		}
		return metav1.APIResource{}, cached.err
	}
	found, ok := cached.resources[gvk.Kind]
	if !ok {
		return metav1.APIResource{}, ErrNoSuchKind
	}
	return found, nil
}

func (c *Client) discover(gv schema.GroupVersion) *versionResources {
	client, err := discovery.NewDiscoveryClientForConfigAndClient(c.config, c.http)
	if err != nil {
		return &versionResources{err: ErrKubeconfig}
	}
	list, err := client.ServerResourcesForGroupVersion(gv.String())
	if err != nil {
		return &versionResources{err: err}
	}
	result := &versionResources{resources: map[string]metav1.APIResource{}}
	for _, resource := range list.APIResources {
		// Subresources such as deployments/status share the kind.
		if !containsSlash(resource.Name) {
			result.resources[resource.Kind] = resource
		}
	}
	return result
}

func containsSlash(name string) bool {
	for _, r := range name {
		if r == '/' {
			return true
		}
	}
	return false
}

// IsNotFound reports whether err means the live object does not exist.
func IsNotFound(err error) bool { return apierrors.IsNotFound(err) && !errors.Is(err, ErrNoSuchKind) }

// Reason names why a request failed in fixed words. Server messages can quote
// object contents, so they are never returned.
func Reason(err error) string {
	var status apierrors.APIStatus
	switch {
	case errors.Is(err, ErrBlocked):
		return "blocked by the dry-run guard"
	case errors.Is(err, ErrNoSuchKind):
		return "the cluster does not serve this kind"
	case errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case apierrors.IsForbidden(err):
		return "forbidden"
	case apierrors.IsUnauthorized(err):
		return "unauthorized"
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err):
		return "rejected as invalid"
	case apierrors.IsConflict(err):
		return "conflict"
	case apierrors.IsNotFound(err):
		return "not found"
	case errors.As(err, &status):
		return fmt.Sprintf("HTTP %d", status.Status().Code)
	default:
		return "request failed"
	}
}
