package cluster

import (
	"context"
	"encoding/json"
	"io"
	"net/url"
)

// crdListPath is the apiextensions.k8s.io/v1 CustomResourceDefinition
// collection. The live schema check reads it with guarded GET requests only.
const crdListPath = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions"

const (
	crdPageSize = "100"
	crdMaxPages = 50
)

// Size caps for the list response: one page, and all pages together.
var (
	crdPageBytes  int64 = 64 << 20
	crdTotalBytes int64 = 128 << 20
)

// ListError is a failed cluster list. Its text is a fixed reason that never
// carries the server's reply.
type ListError struct {
	Kind   ProbeKind
	Reason string
}

func (e *ListError) Error() string { return e.Reason }

// CRDVersion is one served or stored version of a CustomResourceDefinition.
// Schema is the version's openAPIV3Schema, or nil when it declares none.
type CRDVersion struct {
	Name   string
	Schema map[string]any
}

// CRD is the part of a CustomResourceDefinition that schema validation needs.
type CRD struct {
	Name     string
	Group    string
	Kind     string
	Versions []CRDVersion
}

// CustomResourceDefinitions lists the CRDs the cluster serves. Failures carry
// a fixed reason and never the response body.
func (c *Client) CustomResourceDefinitions(ctx context.Context) ([]CRD, error) {
	var crds []CRD
	token := ""
	remaining := crdTotalBytes
	for range crdMaxPages {
		query := url.Values{"limit": {crdPageSize}}
		if token != "" {
			query.Set("continue", token)
		}
		resp, result := c.get(ctx, crdListPath, query.Encode())
		if result.Kind != Reachable {
			return nil, &ListError{Kind: result.Kind, Reason: result.Reason}
		}
		var page struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
				Spec struct {
					Group string `json:"group"`
					Names struct {
						Kind string `json:"kind"`
					} `json:"names"`
					Versions []struct {
						Name   string `json:"name"`
						Served *bool  `json:"served"`
						Schema struct {
							OpenAPIV3Schema map[string]any `json:"openAPIV3Schema"`
						} `json:"schema"`
					} `json:"versions"`
				} `json:"spec"`
			} `json:"items"`
		}
		body := &countingReader{r: io.LimitReader(resp.Body, min(crdPageBytes, remaining+1))}
		decodeErr := json.NewDecoder(body).Decode(&page)
		_ = resp.Body.Close()
		remaining -= body.n
		if remaining < 0 {
			return nil, &ListError{Kind: Unreachable, Reason: "the CustomResourceDefinition list is too large"}
		}
		if decodeErr != nil {
			if ctx.Err() != nil {
				return nil, &ListError{Kind: Unreachable, Reason: connectionFailure(ctx.Err()).Reason}
			}
			return nil, &ListError{Kind: Unreachable, Reason: "the CustomResourceDefinition list could not be read"}
		}
		for _, item := range page.Items {
			crd := CRD{Name: item.Metadata.Name, Group: item.Spec.Group, Kind: item.Spec.Names.Kind}
			for _, version := range item.Spec.Versions {
				// The API server refuses a version it does not serve.
				if version.Served != nil && !*version.Served {
					continue
				}
				crd.Versions = append(crd.Versions, CRDVersion{Name: version.Name, Schema: version.Schema.OpenAPIV3Schema})
			}
			crds = append(crds, crd)
		}
		if page.Metadata.Continue == "" {
			return crds, nil
		}
		token = page.Metadata.Continue
	}
	return nil, &ListError{Kind: Unreachable, Reason: "the CustomResourceDefinition list is too long"}
}

type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}
