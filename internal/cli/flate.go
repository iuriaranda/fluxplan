package cli

import (
	"os/exec"
	"strings"
)

func runFlate(binary, path string, restrictEgress bool, env []string) ([]byte, error) {
	args := []string{"test", "-p", path, "--no-progress"}
	if restrictEgress {
		args = append(args, "--restrict-egress")
	}
	cmd := exec.Command(binary, args...)
	cmd.Env = flateEnv(env)
	return cmd.CombinedOutput()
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
