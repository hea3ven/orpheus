package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type selector struct {
	purpose string
	attempt string // one-based number or "default"
	step    string // empty for an attempt-wide list
}

func (s selector) String() string {
	path := s.purpose + "." + s.attempt
	if s.step != "" {
		path += ".steps." + s.step
	}
	return path
}

type scenario map[selector][]action

func (s scenario) selectActions(invocation selector) (selector, []action, error) {
	for _, attempt := range []string{invocation.attempt, "default"} {
		key := invocation
		key.attempt = attempt
		if actions, ok := s[key]; ok {
			return key, actions, nil
		}
		key.step = ""
		if actions, ok := s[key]; ok {
			return key, actions, nil
		}
	}
	return selector{}, nil, fmt.Errorf("no instructions match %s", invocation)
}

func parseScenario(r io.Reader) (scenario, error) {
	decoder := yaml.NewDecoder(r)
	var doc yaml.Node
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("expected a scenario mapping: %w", err)
	}
	if err := rejectNullKeys(&doc); err != nil {
		return nil, err
	}
	var sections map[string]map[string]yaml.Node
	if err := doc.Decode(&sections); err != nil {
		return nil, fmt.Errorf("expected a scenario mapping: %w", err)
	}
	if len(sections) == 0 {
		return nil, fmt.Errorf("expected implementation or review instructions")
	}
	if err := decoder.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("expected a single YAML document")
	}
	s := scenario{}
	for purpose, attempts := range sections {
		if purpose != "implementation" && purpose != "review" {
			return nil, fmt.Errorf("unknown purpose %q", purpose)
		}
		if len(attempts) == 0 {
			return nil, fmt.Errorf("%s: expected at least one attempt or default", purpose)
		}
		for attempt, node := range attempts {
			if !validAttempt(attempt) && attempt != "default" {
				return nil, fmt.Errorf("%s: expected a positive attempt number or default, got %q", purpose, attempt)
			}
			key := selector{purpose: purpose, attempt: attempt}
			if err := s.addAttempt(key, node); err != nil {
				return nil, fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	return s, nil
}

// yaml.v3 silently drops null keys when decoding into string-keyed maps.
func rejectNullKeys(node *yaml.Node) error {
	for i, child := range node.Content {
		if node.Kind == yaml.MappingNode && i%2 == 0 && child.ShortTag() == "!!null" {
			return fmt.Errorf("line %d: null mapping key", child.Line)
		}
		if err := rejectNullKeys(child); err != nil {
			return err
		}
	}
	return nil
}

func validAttempt(raw string) bool {
	n, err := strconv.Atoi(raw)
	return err == nil && n > 0 && strconv.Itoa(n) == raw
}

func (s scenario) addAttempt(key selector, node yaml.Node) error {
	if key.purpose != "review" || node.Kind != yaml.MappingNode {
		return s.addActions(key, node)
	}
	var fields map[string]yaml.Node
	if err := node.Decode(&fields); err != nil {
		return err
	}
	if len(fields) == 0 {
		return fmt.Errorf("expected default or steps")
	}
	for name, value := range fields {
		switch name {
		case "default":
			if err := s.addActions(key, value); err != nil {
				return err
			}
		case "steps":
			if err := s.addSteps(key, value); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unknown field %q; expected default or steps", name)
		}
	}
	return nil
}

func (s scenario) addSteps(key selector, node yaml.Node) error {
	var steps map[string]yaml.Node
	if err := node.Decode(&steps); err != nil {
		return err
	}
	if len(steps) == 0 {
		return fmt.Errorf("expected a nonempty steps mapping")
	}
	for name, actions := range steps {
		if name == "" || name != strings.TrimSpace(name) {
			return fmt.Errorf("invalid review step name %q", name)
		}
		key.step = name
		if err := s.addActions(key, actions); err != nil {
			return fmt.Errorf("step %q: %w", name, err)
		}
	}
	return nil
}

func (s scenario) addActions(key selector, node yaml.Node) error {
	if node.Kind != yaml.SequenceNode || len(node.Content) == 0 {
		return fmt.Errorf("expected a nonempty action list")
	}
	for _, item := range node.Content {
		a, err := parseAction(item)
		if err != nil {
			return fmt.Errorf("line %d: %w", item.Line, err)
		}
		s[key] = append(s[key], a)
	}
	return nil
}

type action struct {
	name string
	arg  string
}

func (a action) String() string {
	if a.arg == "" {
		return a.name
	}
	return a.name + ": " + a.arg
}

func parseAction(node *yaml.Node) (action, error) {
	name := node.Value
	var arg yaml.Node
	if node.Kind == yaml.MappingNode && len(node.Content) == 2 {
		name, arg = node.Content[0].Value, *node.Content[1]
	} else if node.Kind != yaml.ScalarNode {
		return action{}, fmt.Errorf("expected one action per item")
	}
	value := arg.Value
	switch name {
	case "done", "approve", "send-back":
		if node.Kind != yaml.ScalarNode {
			return action{}, fmt.Errorf("%s takes no argument", name)
		}
	case "add-file", "edit-file", "delete-file":
		if arg.Tag != "!!str" || !checkoutPath(value) {
			return action{}, fmt.Errorf("%s requires a relative checkout file path, got %q", name, value)
		}
	case "open-thread":
		if arg.Tag != "!!str" || strings.TrimSpace(value) == "" {
			return action{}, fmt.Errorf("open-thread requires nonblank text")
		}
	case "exit":
		if _, err := strconv.ParseUint(value, 10, 8); err != nil || arg.Tag != "!!int" {
			return action{}, fmt.Errorf("exit requires an integer from 0 to 255")
		}
	case "sleep":
		if d, err := time.ParseDuration(value); err != nil || d < 0 || arg.Kind != yaml.ScalarNode {
			return action{}, fmt.Errorf("sleep requires a nonnegative duration such as 500ms or 2s")
		}
	default:
		return action{}, fmt.Errorf("unknown action %q", name)
	}
	return action{name: name, arg: value}, nil
}

func checkoutPath(path string) bool {
	if strings.TrimSpace(path) == "" || path == "." || !fs.ValidPath(path) || strings.ContainsAny(path, "\\\x00") {
		return false
	}
	for component := range strings.SplitSeq(path, "/") {
		if strings.EqualFold(component, ".git") {
			return false
		}
	}
	return true
}
