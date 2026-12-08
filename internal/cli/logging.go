package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/hea3ven/orpheus/internal/logging"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// fileLoggingConfig decodes only its section of the shared global config.
// Sibling configuration remains owned and validated by its existing consumers.
type fileLoggingConfig struct {
	Enabled bool
	Level   slog.Level
}

func (c *fileLoggingConfig) UnmarshalYAML(node *yaml.Node) error {
	var raw struct {
		Logging struct {
			File struct {
				Enabled bool    `yaml:"enabled"`
				Level   *string `yaml:"level"`
			} `yaml:"file"`
		} `yaml:"logging"`
	}
	if err := node.Decode(&raw); err != nil {
		return err
	}
	c.Enabled = raw.Logging.File.Enabled
	level := "debug"
	if raw.Logging.File.Level != nil {
		level = *raw.Logging.File.Level
	}
	switch level {
	case "debug":
		c.Level = slog.LevelDebug
	case "info":
		c.Level = slog.LevelInfo
	case "warn":
		c.Level = slog.LevelWarn
	case "error":
		c.Level = slog.LevelError
	default:
		return fmt.Errorf("logging.file.level %q is unsupported; choose debug, info, warn, or error", level)
	}
	return nil
}

type configSource struct {
	path  string
	found bool
}

func (o *rootOptions) configureLogging(command *cobra.Command) (configSource, error) {
	var config logging.Config
	switch {
	case o.debug:
		config.TerminalLevel = new(slog.LevelDebug)
	case o.verbose:
		config.TerminalLevel = new(slog.LevelInfo)
	}

	o.diagnostics = &terminalDiagnostics{output: command.ErrOrStderr()}
	// Isolated evaluations deliberately work without normal invocation state.
	if skipsInvocation(command) {
		o.logger = logging.New(o.diagnostics, config)
		return configSource{}, nil
	}
	var paths state.Paths
	var err error
	if o.invocationDeps != nil {
		paths = o.invocationDeps.paths
	} else {
		paths, err = o.commandOptions.resolvePaths()
	}
	if err != nil {
		return configSource{}, err
	}
	o.commandOptions.Paths = &paths
	const configFile = "config.yaml"
	file := fileLoggingConfig{Level: slog.LevelDebug}
	err = paths.ReadConfigYAML(configFile, &file)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return configSource{}, fmt.Errorf("load logging configuration: %w", err)
	}
	path, _ := paths.ConfigPath(configFile)
	source := configSource{path: path, found: err == nil}
	config.FileLevel = file.Level
	if file.Enabled {
		root, err := o.loggingStateRoot()
		if err != nil {
			_, _ = fmt.Fprintf(command.ErrOrStderr(), "Warning: file logging disabled: %v\n", err)
		} else {
			config.FilePath = filepath.Join(root, "orpheus.log")
		}
	}
	o.logger = logging.New(o.diagnostics, config)
	return source, nil
}

// terminalDiagnostics holds stderr diagnostics while a review tail owns the
// cursor. File records bypass this writer; file sink warnings do not.
type terminalDiagnostics struct {
	mu      sync.Mutex
	output  io.Writer
	pending *bytes.Buffer
}

func (d *terminalDiagnostics) Write(p []byte) (int, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.pending != nil {
		return d.pending.Write(p)
	}
	return d.output.Write(p)
}

func (d *terminalDiagnostics) deferWrites() func() {
	d.mu.Lock()
	d.pending = new(bytes.Buffer)
	d.mu.Unlock()
	return sync.OnceFunc(func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		pending := d.pending
		d.pending = nil
		// Diagnostics are best-effort, as with the direct slog terminal sink.
		_, _ = pending.WriteTo(d.output)
	})
}

func (o *rootOptions) loggingStateRoot() (string, error) {
	env := o.commandOptions.Environment
	if o.invocationDeps != nil {
		env = o.invocationDeps.environment
	}
	if env != nil {
		return state.ResolveStateRoot(state.ResolveOptions{HomeDir: env["HOME"], Env: env})
	}
	home, _ := os.UserHomeDir()
	return state.ResolveStateRoot(state.ResolveOptions{
		HomeDir: home,
		Env:     map[string]string{"XDG_STATE_HOME": os.Getenv("XDG_STATE_HOME")},
	})
}
