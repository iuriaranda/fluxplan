package cli

import (
	"bytes"
	"os/exec"
	"strings"
	"time"
)

// commandWaitDelay bounds how long a canceled command waits for children that
// keep its output pipes open.
var commandWaitDelay = 5 * time.Second

func flateCommand(binary string, env []string, restrictEgress bool, supply []string, args ...string) *exec.Cmd {
	args = append(args, "--no-progress")
	if restrictEgress {
		args = append(args, "--restrict-egress")
	}
	for _, file := range supply {
		args = append(args, "--supply", file)
	}
	cmd := exec.CommandContext(runContext(), binary, args...)
	cmd.Env = flateEnv(env)
	cmd.WaitDelay = commandWaitDelay
	return cmd
}

// diffStripAttrs mirrors the flate defaults except for checksum annotations,
// which must reach rollout analysis before strip hides them from the diff.
var diffStripAttrs = []string{"helm.sh/chart", "app.kubernetes.io/version", "chart"}

func runDiff(binary, path, base string, restrictEgress bool, env, supply []string) ([]byte, string, error) {
	args := []string{"diff", "-p", path, "--base", base, "-o", "json"}
	for _, attr := range diffStripAttrs {
		args = append(args, "--strip-attr", attr)
	}
	cmd := flateCommand(binary, env, restrictEgress, supply, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	return output, stderr.String(), err
}

func flateEnv(env []string) []string {
	// An empty, non-nil slice prevents exec from inheriting the parent environment.
	allowed := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "PATH", "HOME", "TMPDIR", "TMP", "TEMP", "LANG", "TZ",
			"SSL_CERT_FILE", "SSL_CERT_DIR",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy",
			"DOCKER_CONFIG", "XDG_CONFIG_HOME", "XDG_CACHE_HOME":
			allowed = append(allowed, entry)
		default:
			if strings.HasPrefix(key, "LC_") {
				allowed = append(allowed, entry)
			}
		}
	}
	return allowed
}

func runValidationBuild(binary, path string, restrictEgress bool, env, supply []string, options validationOptions) (*validationReport, string, error) {
	cmd := flateCommand(binary, env, restrictEgress, supply, "build", "-p", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	report := options.validate(stdout)
	err = cmd.Wait()
	return report, stderr.String(), err
}
