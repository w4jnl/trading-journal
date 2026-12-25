package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/w4jnl/trading-journal/internal/config"
)

const defaultConfigPath = "config.yaml"

// splitConfigFlag takes the config flag out of a command line, wherever it
// stands, in the four spellings Go's flag package accepts for the server
// (-config x, --config x, -config=x, --config=x). given reports whether it
// was there at all; the rest keeps its order.
func splitConfigFlag(args []string) (path string, given bool, rest []string) {
	path = defaultConfigPath
	for i := 0; i < len(args); i++ {
		name, value, hasValue := strings.Cut(args[i], "=")
		if name != "-config" && name != "--config" {
			rest = append(rest, args[i])
			continue
		}
		switch {
		case hasValue:
			path, given = value, true
		case i+1 < len(args):
			i++
			path, given = args[i], true
		default:
			path, given = "", true // named without a value: configMustExist refuses it
		}
	}
	return path, given, rest
}

// configMustExist refuses a config file that was named but is not there.
// config.Load falls back to defaults for a missing file, which is right for
// a first boot and wrong here: `users reset` would set the password in a new
// empty database and report success.
func configMustExist(path string, given bool) error {
	if !given {
		return nil
	}
	if path == "" {
		return errors.New("-config needs a path")
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("config file %s does not exist", path)
	} else if err != nil {
		return fmt.Errorf("config file: %w", err)
	}
	return nil
}

// runHealthcheck asks the running server's /healthz and fails unless it is
// well: the container's HEALTHCHECK, since the image has no shell or curl.
func runHealthcheck(cfgPath string) error {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", cfg.Server.Port))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 200)) // the status alone says enough if this fails
		return fmt.Errorf("healthz: %s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}
