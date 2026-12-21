package cli_test

import (
	"bytes"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/iuriaranda/fluxplan/internal/cli"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v4"
)

func TestActionInputsMatchFlags(t *testing.T) {
	var help bytes.Buffer
	cli.Run([]string{"-help"}, nil, io.Discard, &help)
	flags := regexp.MustCompile("(?m)^  -([a-z-]+)\\b").FindAllStringSubmatch(help.String(), -1)
	require.NotEmpty(t, flags)

	var action struct {
		Inputs map[string]any
		Runs   struct{ Env map[string]string }
	}
	data, err := os.ReadFile("../../action.yml")
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(data, &action))
	var inputs []string
	env := map[string]string{}
	for _, match := range flags {
		name := match[1]
		if name == "o" { // alias of --output
			continue
		}
		inputs = append(inputs, name)
		key := "FLUXPLAN_" + strings.ToUpper(strings.ReplaceAll(name, "-", "_"))
		if name == "schema-location" {
			key = "FLUXPLAN_SCHEMA_LOCATIONS"
		}
		env[key] = "${{ inputs." + name + " }}"
	}
	require.Len(t, action.Inputs, len(inputs))
	for _, name := range inputs {
		require.Contains(t, action.Inputs, name)
	}
	require.Equal(t, env, action.Runs.Env)
}
