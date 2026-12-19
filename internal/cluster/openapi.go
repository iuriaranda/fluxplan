package cluster

import (
	"context"
	"errors"
	"io"
	"regexp"
)

// OpenAPI reads the discovery index (empty groupPath) or one conventional
// group-version document. Never follow a URL supplied by the discovery server.
func (c *Client) OpenAPI(ctx context.Context, groupPath string) ([]byte, error) {
	route := "/openapi/v3"
	if groupPath != "" {
		if !openAPIGroupPath.MatchString(groupPath) {
			return nil, errors.New("invalid OpenAPI group path")
		}
		route += "/" + groupPath
	}
	resp, result := c.get(ctx, route, "")
	if result.Kind != Reachable {
		return nil, errors.New(result.Reason)
	}
	const limit = 32 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	_ = resp.Body.Close()
	if err != nil || len(data) > limit {
		return nil, errors.New("the OpenAPI document could not be read")
	}
	return data, nil
}

var openAPIGroupPath = regexp.MustCompile(`^(api/v[0-9]+|apis/[a-z0-9][-a-z0-9.]*/v[0-9]+((alpha|beta)[0-9]+)?)$`)
