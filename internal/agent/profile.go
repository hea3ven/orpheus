// Package agent defines backend-neutral agent prompt, profile, and command helpers.
package agent

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/hea3ven/orpheus/internal/agentexec"
	"github.com/hea3ven/orpheus/internal/state"
	"github.com/hea3ven/orpheus/internal/taskstate"
	"gopkg.in/yaml.v3"
)

const (
	// ConfigFile is the Orpheus global configuration file containing agent profiles.
	ConfigFile = "config.yaml"

	promptToken      = "{{prompt}}"
	sessionNameToken = "{{session_name}}"

	codexHarness       = "codex"
	codexCommand       = "codex"
	codexYoloArg       = "--dangerously-bypass-approvals-and-sandbox"
	piHarness          = "pi"
	piCommand          = "pi"
	antigravityHarness = "antigravity"
	antigravityCommand = "agy"
	antigravityYoloArg = "--dangerously-skip-permissions"
)

type harnessDescriptor struct {
	name           string
	displayName    string
	supportsResume bool
	resolve        func(agentName string, profile Profile, values InterpolationValues) CommandSnapshot
}

var harnessDescriptors = []harnessDescriptor{
	{
		name:           codexHarness,
		displayName:    "Codex",
		supportsResume: true,
		resolve:        resolveCodexProfile,
	},
	{
		name:           piHarness,
		displayName:    "Pi",
		supportsResume: true,
		resolve:        resolvePiProfile,
	},
	{
		name:           antigravityHarness,
		displayName:    "Antigravity",
		supportsResume: false,
		resolve:        resolveAntigravityProfile,
	},
}

func lookupHarnessDescriptor(harness string) (harnessDescriptor, bool) {
	normalized := strings.ToLower(strings.TrimSpace(harness))
	for _, desc := range harnessDescriptors {
		if desc.name == normalized {
			return desc, true
		}
	}
	return harnessDescriptor{}, false
}

func supportedHarnessNames() []string {
	names := make([]string, len(harnessDescriptors))
	for i, desc := range harnessDescriptors {
		names[i] = desc.name
	}
	return names
}

func formatSupportedHarnesses() string {
	return strings.Join(supportedHarnessNames(), ", ")
}

func formatResumableHarnesses() string {
	var names []string
	for _, desc := range harnessDescriptors {
		if desc.supportsResume {
			names = append(names, desc.displayName)
		}
	}
	switch len(names) {
	case 0:
		return "none"
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	default:
		return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
	}
}

// Config is Orpheus' global agent profile configuration.
type Config struct {
	Defaults AgentDefaults      `yaml:"-"`
	Agents   map[string]Profile `yaml:"-"`
}

// AgentDefaults names purpose-specific default agent profiles.
type AgentDefaults struct {
	Implementer          string `yaml:"implementer"`
	Reviewer             string `yaml:"reviewer"`
	SyncConflictResolver string `yaml:"sync_conflict_resolver"`
}

// UnmarshalYAML decodes the agents.defaults/profiles shape.
func (c *Config) UnmarshalYAML(value *yaml.Node) error {
	var raw struct {
		Agents  yaml.Node `yaml:"agents"`
		Reviews yaml.Node `yaml:"reviews"`
	}
	if err := value.Decode(&raw); err != nil {
		return err
	}

	*c = Config{}
	if raw.Agents.Kind == 0 {
		return nil
	}

	var nested struct {
		Defaults AgentDefaults      `yaml:"defaults"`
		Profiles map[string]Profile `yaml:"profiles"`
	}
	if err := raw.Agents.Decode(&nested); err != nil {
		return err
	}
	c.Defaults = nested.Defaults
	c.Agents = nested.Profiles
	return nil
}

// Profile describes one directly executed agent command.
type Profile struct {
	Command      string   `yaml:"command"`
	Args         []string `yaml:"args,omitempty"`
	Interactive  bool     `yaml:"interactive,omitempty"`
	Harness      string   `yaml:"harness,omitempty"`
	Model        string   `yaml:"model,omitempty"`
	Thinking     string   `yaml:"thinking,omitempty"`
	PromptAppend string   `yaml:"prompt_append,omitempty"`
}

// CommandSnapshot is the resolved command line for one dispatch.
type CommandSnapshot struct {
	AgentName   string
	Command     string
	Args        []string
	Selection   taskstate.AgentSelection
	Harness     string
	Model       string
	Thinking    string
	Interactive bool
	Prompt      string
}

// AgentSelection returns the normalized model-cohort selection for this command.
func (s CommandSnapshot) AgentSelection() taskstate.AgentSelection {
	if !s.Selection.IsZero() {
		return taskstate.NewAgentSelection(s.Selection.Harness, s.Selection.Model, s.Selection.Thinking)
	}
	return taskstate.NewAgentSelection(s.Harness, s.Model, s.Thinking)
}

// ExecCommand returns the harness-neutral process invocation for this command.
func (s CommandSnapshot) ExecCommand() agentexec.Command {
	return agentexec.Command{
		Name:    s.AgentName,
		Harness: s.Harness,
		Command: s.Command,
		Args:    append([]string{}, s.Args...),
	}
}

// UnmarshalYAML decodes an agent profile while preserving backwards
// compatibility for profiles that predate the interactive flag.
func (p *Profile) UnmarshalYAML(value *yaml.Node) error {
	type profile Profile
	decoded := profile{Interactive: true}
	if err := value.Decode(&decoded); err != nil {
		return err
	}
	*p = Profile(decoded)
	return nil
}

// InterpolationValues are values available to agent profile command templates.
type InterpolationValues struct {
	SessionName string
}

// LoadConfig reads and validates the global Orpheus agent configuration.
func LoadConfig(paths state.Paths) (Config, error) {
	var config Config
	if err := paths.ReadConfigYAML(ConfigFile, &config); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, fmt.Errorf(
				"load agent profiles from %s: file does not exist; create it with agents.defaults and agents.profiles entries: %w",
				ConfigFile,
				err,
			)
		}
		return Config{}, fmt.Errorf("load agent profiles from %s: %w", ConfigFile, err)
	}

	normalized, err := config.normalized()
	if err != nil {
		return Config{}, fmt.Errorf("load agent profiles from %s: %w", ConfigFile, err)
	}
	return normalized, nil
}

// ResolveCommand resolves selectedAgent, or agents.defaults.implementer when
// selectedAgent is blank, and applies standard profile interpolation.
func (c Config) ResolveCommand(selectedAgent string) (CommandSnapshot, error) {
	return c.ResolveImplementerCommand(selectedAgent)
}

// ResolveImplementerCommand resolves selectedAgent, or agents.defaults.implementer
// when selectedAgent is blank.
func (c Config) ResolveImplementerCommand(selectedAgent string) (CommandSnapshot, error) {
	return c.ResolveImplementerCommandWithValues(selectedAgent, InterpolationValues{})
}

// ResolveCommandWithValues resolves selectedAgent, or agents.defaults.implementer
// when selectedAgent is blank, and applies profile interpolation.
func (c Config) ResolveCommandWithValues(selectedAgent string, values InterpolationValues) (CommandSnapshot, error) {
	return c.ResolveImplementerCommandWithValues(selectedAgent, values)
}

// ResolveImplementerCommandWithValues resolves selectedAgent, or
// agents.defaults.implementer when selectedAgent is blank, and applies profile
// interpolation.
func (c Config) ResolveImplementerCommandWithValues(selectedAgent string, values InterpolationValues) (CommandSnapshot, error) {
	normalized, err := c.normalized()
	if err != nil {
		return CommandSnapshot{}, err
	}

	agentName := strings.TrimSpace(selectedAgent)
	if agentName == "" {
		agentName = strings.TrimSpace(normalized.Defaults.Implementer)
	}
	return normalized.resolveAgentProfile(agentName, values)
}

// ResolveImplementerProfile resolves selectedAgent, or agents.defaults.implementer
// when selectedAgent is blank, and returns the normalized profile.
func (c Config) ResolveImplementerProfile(selectedAgent string) (string, Profile, error) {
	normalized, err := c.normalized()
	if err != nil {
		return "", Profile{}, err
	}

	agentName := strings.TrimSpace(selectedAgent)
	if agentName == "" {
		agentName = strings.TrimSpace(normalized.Defaults.Implementer)
	}
	profile, ok := normalized.Agents[agentName]
	if !ok {
		return "", Profile{}, fmt.Errorf(
			"agent profile %q is not configured; configured agents: %s",
			agentName,
			strings.Join(normalized.agentNames(), ", "),
		)
	}
	return agentName, profile, nil
}

// ResolveReviewerCommand resolves selectedAgent, or agents.defaults.reviewer
// when selectedAgent is blank.
func (c Config) ResolveReviewerCommand(selectedAgent string) (CommandSnapshot, error) {
	return c.ResolveReviewerCommandWithValues(selectedAgent, InterpolationValues{})
}

// ResolveReviewerCommandWithValues resolves selectedAgent, or
// agents.defaults.reviewer when selectedAgent is blank, and applies profile
// interpolation.
func (c Config) ResolveReviewerCommandWithValues(selectedAgent string, values InterpolationValues) (CommandSnapshot, error) {
	normalized, err := c.normalized()
	if err != nil {
		return CommandSnapshot{}, err
	}

	agentName := strings.TrimSpace(selectedAgent)
	if agentName == "" {
		agentName = strings.TrimSpace(normalized.Defaults.Reviewer)
	}
	if agentName == "" {
		return CommandSnapshot{}, errors.New("agents.defaults.reviewer is required for agent_review steps without an agent override")
	}
	return normalized.resolveAgentProfile(agentName, values)
}

// ResolveReviewerProfile resolves selectedAgent, or agents.defaults.reviewer
// when selectedAgent is blank, and returns the normalized profile.
func (c Config) ResolveReviewerProfile(selectedAgent string) (string, Profile, error) {
	normalized, err := c.normalized()
	if err != nil {
		return "", Profile{}, err
	}

	agentName := strings.TrimSpace(selectedAgent)
	if agentName == "" {
		agentName = strings.TrimSpace(normalized.Defaults.Reviewer)
	}
	if agentName == "" {
		return "", Profile{}, errors.New("agents.defaults.reviewer is required for agent_review steps without an agent override")
	}
	profile, ok := normalized.Agents[agentName]
	if !ok {
		return "", Profile{}, fmt.Errorf(
			"agent profile %q is not configured; configured agents: %s",
			agentName,
			strings.Join(normalized.agentNames(), ", "),
		)
	}
	return agentName, profile, nil
}

// ResolveSyncConflictResolverCommand resolves the conflict-specific default
// agent profile, falling back to agents.defaults.implementer when unset.
func (c Config) ResolveSyncConflictResolverCommand(values InterpolationValues) (CommandSnapshot, error) {
	normalized, err := c.normalized()
	if err != nil {
		return CommandSnapshot{}, err
	}

	agentName := strings.TrimSpace(normalized.Defaults.SyncConflictResolver)
	if agentName == "" {
		agentName = strings.TrimSpace(normalized.Defaults.Implementer)
	}
	return normalized.resolveAgentProfile(agentName, values)
}

func (c Config) resolveAgentProfile(agentName string, values InterpolationValues) (CommandSnapshot, error) {
	profile, ok := c.Agents[agentName]
	if !ok {
		return CommandSnapshot{}, fmt.Errorf(
			"agent profile %q is not configured; configured agents: %s",
			agentName,
			strings.Join(c.agentNames(), ", "),
		)
	}

	if desc, ok := lookupHarnessDescriptor(profile.Harness); ok {
		return desc.resolve(agentName, profile, values), nil
	}

	args := make([]string, len(profile.Args))
	for i, arg := range profile.Args {
		args[i] = interpolateProfileValue(arg, values)
	}

	selection := taskstate.NewAgentSelection(profile.Harness, profile.Model, profile.Thinking)
	return CommandSnapshot{
		AgentName:   agentName,
		Command:     interpolateProfileValue(profile.Command, values),
		Args:        args,
		Selection:   selection,
		Harness:     selection.Harness,
		Model:       selection.Model,
		Thinking:    selection.Thinking,
		Interactive: profile.Interactive,
		Prompt:      RenderBootstrapPrompt(),
	}, nil
}

func (c Config) normalized() (Config, error) {
	defaults := AgentDefaults{
		Implementer:          strings.TrimSpace(c.Defaults.Implementer),
		Reviewer:             strings.TrimSpace(c.Defaults.Reviewer),
		SyncConflictResolver: strings.TrimSpace(c.Defaults.SyncConflictResolver),
	}
	if defaults.Implementer == "" {
		return Config{}, errors.New("agents.defaults.implementer is required")
	}

	if len(c.Agents) == 0 {
		return Config{}, errors.New("agents must define at least one profile")
	}

	agents := make(map[string]Profile, len(c.Agents))
	for rawName, rawProfile := range c.Agents {
		name := strings.TrimSpace(rawName)
		if name == "" {
			return Config{}, errors.New("agent profile name is required")
		}
		if _, exists := agents[name]; exists {
			return Config{}, fmt.Errorf("agent profile %q is duplicated after trimming whitespace", name)
		}

		profile, err := normalizeProfile(name, rawProfile)
		if err != nil {
			return Config{}, err
		}
		agents[name] = profile
	}

	if _, ok := agents[defaults.Implementer]; !ok {
		return Config{}, fmt.Errorf(
			"agents.defaults.implementer %q does not match a configured agent; configured agents: %s",
			defaults.Implementer,
			strings.Join(agentNames(agents), ", "),
		)
	}
	if defaults.Reviewer != "" {
		if _, ok := agents[defaults.Reviewer]; !ok {
			return Config{}, fmt.Errorf(
				"agents.defaults.reviewer %q does not match a configured agent; configured agents: %s",
				defaults.Reviewer,
				strings.Join(agentNames(agents), ", "),
			)
		}
	}
	if defaults.SyncConflictResolver != "" {
		if _, ok := agents[defaults.SyncConflictResolver]; !ok {
			return Config{}, fmt.Errorf(
				"agents.defaults.sync_conflict_resolver %q does not match a configured agent; configured agents: %s",
				defaults.SyncConflictResolver,
				strings.Join(agentNames(agents), ", "),
			)
		}
	}

	return Config{Defaults: defaults, Agents: agents}, nil
}

func normalizeProfile(name string, profile Profile) (Profile, error) {
	command := strings.TrimSpace(profile.Command)
	args := make([]string, len(profile.Args))
	for i, arg := range profile.Args {
		if err := validateInterpolationToken(fmt.Sprintf("agents.profiles.%s.args[%d]", name, i), arg); err != nil {
			return Profile{}, err
		}
		args[i] = arg
	}
	harness := strings.ToLower(strings.TrimSpace(profile.Harness))
	model := strings.TrimSpace(profile.Model)
	thinking := strings.TrimSpace(profile.Thinking)
	promptAppend := strings.TrimSpace(profile.PromptAppend)

	if harness != "" {
		desc, ok := lookupHarnessDescriptor(harness)
		if !ok {
			return Profile{}, fmt.Errorf("agents.profiles.%s.harness %q is not supported; supported harnesses: %s", name, harness, formatSupportedHarnesses())
		}
		return normalizeStructuredProfile(structuredProfileOptions{
			name:           name,
			profile:        profile,
			command:        command,
			args:           args,
			harness:        desc.name,
			model:          model,
			thinking:       thinking,
			promptAppend:   promptAppend,
			displayHarness: desc.displayName,
		})
	}
	return normalizeRawProfile(rawProfileOptions{
		name:         name,
		profile:      profile,
		command:      command,
		args:         args,
		harness:      harness,
		model:        model,
		thinking:     thinking,
		promptAppend: promptAppend,
	})
}

type structuredProfileOptions struct {
	name           string
	profile        Profile
	command        string
	args           []string
	harness        string
	model          string
	thinking       string
	promptAppend   string
	displayHarness string
}

type rawProfileOptions struct {
	name         string
	profile      Profile
	command      string
	args         []string
	harness      string
	model        string
	thinking     string
	promptAppend string
}

func normalizeStructuredProfile(opts structuredProfileOptions) (Profile, error) {
	if opts.command != "" || len(opts.args) > 0 {
		return Profile{}, fmt.Errorf(
			"agents.profiles.%s mixes structured %s configuration with raw command/args; "+
				"use harness: %s with model and no command/args, or remove harness/model for a generic raw command profile",
			opts.name,
			opts.displayHarness,
			opts.harness,
		)
	}
	if opts.model == "" {
		return Profile{}, fmt.Errorf("agents.profiles.%s.model is required for harness: %s", opts.name, opts.harness)
	}
	return Profile{
		Interactive:  opts.profile.Interactive,
		Harness:      opts.harness,
		Model:        opts.model,
		Thinking:     opts.thinking,
		PromptAppend: opts.promptAppend,
	}, nil
}

func normalizeRawProfile(opts rawProfileOptions) (Profile, error) {
	if opts.command == "" {
		return Profile{}, fmt.Errorf("agents.profiles.%s.command is required", opts.name)
	}
	if err := validateInterpolationToken(fmt.Sprintf("agents.profiles.%s.command", opts.name), opts.command); err != nil {
		return Profile{}, err
	}
	if opts.model != "" {
		return Profile{}, fmt.Errorf(
			"agents.profiles.%s.model requires structured harness: %s; remove model for a generic raw command profile",
			opts.name,
			formatSupportedHarnesses(),
		)
	}
	if opts.thinking != "" {
		return Profile{}, fmt.Errorf(
			"agents.profiles.%s.thinking requires structured harness: %s; remove thinking for a generic raw command profile",
			opts.name,
			formatSupportedHarnesses(),
		)
	}
	if opts.promptAppend != "" {
		return Profile{}, fmt.Errorf(
			"agents.profiles.%s.prompt_append requires structured harness: %s; "+
				"use a structured harness profile, or compose supplemental instructions directly "+
				"in the raw command's {{prompt}} argument",
			opts.name,
			formatSupportedHarnesses(),
		)
	}
	return Profile{
		Command:     opts.command,
		Args:        opts.args,
		Interactive: opts.profile.Interactive,
		Harness:     opts.harness,
		Model:       opts.model,
	}, nil
}

func resolveCodexProfile(agentName string, profile Profile, values InterpolationValues) CommandSnapshot {
	args := []string{}
	if !profile.Interactive {
		args = append(args, "exec")
	}
	args = append(args,
		"--model",
		profile.Model,
		codexYoloArg,
	)
	if profile.Thinking != "" {
		args = append(args, "-c", "model_reasoning_effort="+profile.Thinking)
	}
	prompt := prefixedSessionPrompt(values, profile.PromptAppend)
	args = append(args, prompt)
	return newCommandSnapshot(agentName, codexCommand, args, profile, prompt)
}

func resolveAntigravityProfile(agentName string, profile Profile, values InterpolationValues) CommandSnapshot {
	modeFlag := "--print"
	if profile.Interactive {
		modeFlag = "--prompt-interactive"
	}
	args := []string{
		"--model",
		profile.Model,
		antigravityYoloArg,
	}
	if profile.Thinking != "" {
		args = append(args, "--effort", profile.Thinking)
	}
	prompt := prefixedSessionPrompt(values, profile.PromptAppend)
	// Mode flags take the prompt as their argument, so place them right before prompt.
	args = append(args, modeFlag, prompt)
	return newCommandSnapshot(agentName, antigravityCommand, args, profile, prompt)
}

func resolvePiProfile(agentName string, profile Profile, values InterpolationValues) CommandSnapshot {
	args := []string{}
	if !profile.Interactive {
		args = append(args, "--print")
	}
	args = append(args, "--model", profile.Model)
	if profile.Thinking != "" {
		args = append(args, "--thinking", profile.Thinking)
	}
	if strings.TrimSpace(values.SessionName) != "" {
		args = append(args, "--name", values.SessionName)
	}
	prompt := RenderEffectivePrompt(profile.PromptAppend)
	args = append(args, prompt)
	return newCommandSnapshot(agentName, piCommand, args, profile, prompt)
}

func newCommandSnapshot(agentName string, command string, args []string, profile Profile, prompt string) CommandSnapshot {
	selection := taskstate.NewAgentSelection(profile.Harness, profile.Model, profile.Thinking)
	return CommandSnapshot{
		AgentName:   agentName,
		Command:     command,
		Args:        args,
		Selection:   selection,
		Harness:     selection.Harness,
		Model:       selection.Model,
		Thinking:    selection.Thinking,
		Interactive: profile.Interactive,
		Prompt:      prompt,
	}
}

func prefixedSessionPrompt(values InterpolationValues, promptAppend string) string {
	return values.SessionName + " - " + RenderEffectivePrompt(promptAppend)
}

func validateInterpolationToken(field string, value string) error {
	withoutSupportedTokens := value
	for _, token := range supportedInterpolationTokens() {
		withoutSupportedTokens = strings.ReplaceAll(withoutSupportedTokens, token, "")
	}
	if strings.Contains(withoutSupportedTokens, "{{") || strings.Contains(withoutSupportedTokens, "}}") {
		return fmt.Errorf(
			"%s contains an unsupported interpolation token; supported interpolation tokens: %s",
			field,
			strings.Join(supportedInterpolationTokens(), ", "),
		)
	}
	return nil
}

func interpolateProfileValue(value string, values InterpolationValues) string {
	replacer := strings.NewReplacer(
		promptToken, RenderBootstrapPrompt(),
		sessionNameToken, values.SessionName,
	)
	return replacer.Replace(value)
}

func supportedInterpolationTokens() []string {
	return []string{promptToken, sessionNameToken}
}

func (c Config) agentNames() []string {
	return agentNames(c.Agents)
}

func agentNames(agents map[string]Profile) []string {
	names := make([]string, 0, len(agents))
	for name := range agents {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
