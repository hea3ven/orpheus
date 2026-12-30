package taskbranch

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/hea3ven/orpheus/internal/state"
	"gopkg.in/yaml.v3"
)

const configFile = "config.yaml"

// WorkDirectory configures the default work directory for new task workflows.
type WorkDirectory string

const (
	// WorkDirectoryWorktree uses a dedicated Orpheus Git worktree.
	WorkDirectoryWorktree WorkDirectory = "worktree"
	// WorkDirectoryRepoRoot uses the registered repository root checkout.
	WorkDirectoryRepoRoot WorkDirectory = "repo-root"
)

// Config is the tasks section of Orpheus' shared global configuration.
type Config struct {
	Template      string
	WorkDirectory WorkDirectory
}

// UnmarshalYAML decodes the tasks section from config.yaml.
func (c *Config) UnmarshalYAML(value *yaml.Node) error {
	var raw struct {
		Tasks yaml.Node `yaml:"tasks"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*c = Config{}
	if raw.Tasks.Kind == 0 {
		return nil
	}
	var nested struct {
		Template      string        `yaml:"branch_template"`
		WorkDirectory WorkDirectory `yaml:"work_directory"`
	}
	if err := raw.Tasks.Decode(&nested); err != nil {
		return err
	}
	c.Template = nested.Template
	c.WorkDirectory = nested.WorkDirectory
	return nil
}

// ValidateWorkDirectory accepts an inherited empty value or a supported work directory.
func ValidateWorkDirectory(dir WorkDirectory) error {
	switch normalizeWorkDirectory(dir) {
	case "", WorkDirectoryWorktree, WorkDirectoryRepoRoot:
		return nil
	default:
		return fmt.Errorf("tasks work_directory %q is invalid; expected %q or %q", dir, WorkDirectoryWorktree, WorkDirectoryRepoRoot)
	}
}

// ResolveWorkDirectory applies explicit task, repository, global, and built-in defaults.
func ResolveWorkDirectory(task, repository, global WorkDirectory) WorkDirectory {
	for _, candidate := range []WorkDirectory{task, repository, global} {
		if candidate = normalizeWorkDirectory(candidate); candidate != "" {
			return candidate
		}
	}
	return WorkDirectoryWorktree
}

func normalizeWorkDirectory(dir WorkDirectory) WorkDirectory {
	return WorkDirectory(strings.TrimSpace(string(dir)))
}

// LoadConfig reads and validates global task configuration. A missing shared
// configuration file leaves global settings unset so callers use built-in defaults.
func LoadConfig(paths state.Paths) (Config, error) {
	var config Config
	if err := paths.ReadConfigYAML(configFile, &config); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, nil
		}
		return Config{}, fmt.Errorf("load task configuration from %s: %w", configFile, err)
	}
	config.Template = strings.TrimSpace(config.Template)
	if err := ValidateTemplate(config.Template); err != nil {
		return Config{}, fmt.Errorf("load task configuration from %s: %w", configFile, err)
	}
	config.WorkDirectory = normalizeWorkDirectory(config.WorkDirectory)
	if err := ValidateWorkDirectory(config.WorkDirectory); err != nil {
		return Config{}, fmt.Errorf("load task configuration from %s: %w", configFile, err)
	}
	return config, nil
}
