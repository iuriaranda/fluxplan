package cluster

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/url"
)

// crdListPath is the apiextensions.k8s.io/v1 CustomResourceDefinition
// collection. The live schema check reads it with guarded GET requests only.
const crdListPath = "/apis/apiextensions.k8s.io/v1/customresourcedefinitions"

const (
	crdPageSize  = "100"
	crdMaxPages  = 50
	crdPageBytes = 64 << 20
)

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
	for range crdMaxPages {
		query := url.Values{"limit": {crdPageSize}}
		if token != "" {
			query.Set("continue", token)
		}
		resp, result := c.get(ctx, crdListPath, query.Encode())
		if result.Kind != Reachable {
			return nil, errors.New(result.Reason)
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
						Schema struct {
							OpenAPIV3Schema map[string]any `json:"openAPIV3Schema"`
						} `json:"schema"`
					} `json:"versions"`
				} `json:"spec"`
			} `json:"items"`
		}
		decodeErr := json.NewDecoder(io.LimitReader(resp.Body, crdPageBytes)).Decode(&page)
		_ = resp.Body.Close()
		if decodeErr != nil {
			if ctx.Err() != nil {
				return nil, errors.New(connectionFailure(ctx.Err()).Reason)
			}
			return nil, errors.New("the CustomResourceDefinition list could not be read")
		}
		for _, item := range page.Items {
			crd := CRD{Name: item.Metadata.Name, Group: item.Spec.Group, Kind: item.Spec.Names.Kind}
			for _, version := range item.Spec.Versions {
				crd.Versions = append(crd.Versions, CRDVersion{Name: version.Name, Schema: version.Schema.OpenAPIV3Schema})
			}
			crds = append(crds, crd)
		}
		if page.Metadata.Continue == "" {
			return crds, nil
		}
		token = page.Metadata.Continue
	}
	return nil, errors.New("the CustomResourceDefinition list is too long")
}
