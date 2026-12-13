package turnable

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Keygen shells out to Turnable's own 'config keygen' to mint a fresh
// ML-KEM-768 keypair. Exported so the API layer can expose a "generate" button without going through AddProfile.
func Keygen(ctx context.Context, binPath string) (pubKey, privKey string, err error) {
	cmd := exec.CommandContext(ctx, binPath, "config", "keygen")
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("turnable config keygen: %w", err)
	}

	scanner := bufio.NewScanner(bytes.NewReader(out))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		switch {
		case strings.HasPrefix(line, "pub_key="):
			pubKey = strings.TrimPrefix(line, "pub_key=")
		case strings.HasPrefix(line, "priv_key="):
			privKey = strings.TrimPrefix(line, "priv_key=")
		}
	}
	if pubKey == "" || privKey == "" {
		return "", "", fmt.Errorf("turnable config keygen: could not parse pub_key/priv_key from output: %q", out)
	}
	return pubKey, privKey, nil
}

// GenerateClientURI shells out to 'config generate' for the user's turnable:// link. Since 0.10 the
// link is a versioned, deflate-compressed binary encoding of the client config, so it's left to
// the binary itself rather than re-implemented here. It also validates the whole server config.
func GenerateClientURI(ctx context.Context, binPath, configPath, userUUID string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, binPath, "config", "generate", userUUID, "-c", configPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()

	if err == nil {
		// Turnable logs to stdout too, so pick the link out by its scheme rather than taking the whole output.
		scanner := bufio.NewScanner(bytes.NewReader(out))
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			if line := strings.TrimSpace(scanner.Text()); strings.HasPrefix(line, "turnable://") {
				return line, nil
			}
		}
		err = errors.New("no turnable:// link in output")
	}

	detail := strings.TrimSpace(stderr.String() + "\n" + string(out))
	return "", fmt.Errorf("turnable config generate: %w: %s (the panel needs Turnable 0.10 or newer: update it on the Kernels page)", err, detail)
}
