// Command sandbox-agent plays one scenario list for a raw Orpheus agent launch.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

func main() {
	status, err := run()
	if err != nil {
		fmt.Fprintln(os.Stderr, "sandbox-agent:", err)
		os.Exit(1)
	}
	os.Exit(status)
}

func run() (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	sandbox := filepath.Dir(filepath.Dir(exe))
	path := filepath.Join(sandbox, "scenario.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	s, err := parseScenario(bytes.NewReader(data))
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	task := os.Getenv("ORPHEUS_TASK_ID")
	invocation, err := currentInvocation(task, readWorkflow)
	if err != nil {
		return 0, err
	}
	key, actions, err := s.selectActions(invocation)
	if err != nil {
		return 0, fmt.Errorf("%s: %s: %w", path, task, err)
	}
	fmt.Printf("sandbox-agent: %s %s selected scenario.yaml: %s\n", task, invocation, key)
	checkout, err := os.OpenRoot(os.Getenv("ORPHEUS_WORKTREE"))
	if err != nil {
		return 0, err
	}
	defer func() { _ = checkout.Close() }()
	for i, a := range actions {
		fmt.Printf("sandbox-agent: %d. %s\n", i+1, a)
		if a.name == "exit" {
			return strconv.Atoi(a.arg)
		}
		if err := a.execute(task, checkout, sandbox); err != nil {
			return 0, fmt.Errorf("%s action %d (%s): %w", key, i+1, a.name, err)
		}
	}
	return 0, nil
}

func readWorkflow(task string) ([]byte, error) {
	cmd := exec.Command("orpheus", "task", "show", "workflow", task, "--json")
	cmd.Stderr = os.Stderr
	return cmd.Output()
}

func currentInvocation(task string, lookupWorkflow func(string) ([]byte, error)) (selector, error) {
	if task == "" {
		return selector{}, fmt.Errorf("missing ORPHEUS_TASK_ID")
	}
	switch purpose := os.Getenv("ORPHEUS_AGENT_PURPOSE"); purpose {
	case "implementation":
		// ORPHEUS_PHASE indexes all phases, not just implementations.
		data, err := lookupWorkflow(task)
		if err != nil {
			return selector{}, fmt.Errorf("read workflow for %s: %w", task, err)
		}
		var workflow struct {
			Phase   string `json:"phase"`
			Attempt int    `json:"phase_attempt"`
		}
		if err := json.Unmarshal(data, &workflow); err != nil {
			return selector{}, fmt.Errorf("decode workflow for %s: %w", task, err)
		}
		if workflow.Phase != purpose || workflow.Attempt < 1 {
			return selector{}, fmt.Errorf("expected an implementation attempt for %s, got %s attempt %d", task, workflow.Phase, workflow.Attempt)
		}
		return selector{purpose: purpose, attempt: strconv.Itoa(workflow.Attempt)}, nil
	case "review":
		attempt, step := os.Getenv("ORPHEUS_REVIEW_ATTEMPT"), os.Getenv("ORPHEUS_REVIEW_STEP")
		if !validAttempt(attempt) || step == "" {
			return selector{}, fmt.Errorf("review requires ORPHEUS_REVIEW_ATTEMPT and ORPHEUS_REVIEW_STEP")
		}
		return selector{purpose: purpose, attempt: attempt, step: step}, nil
	default:
		return selector{}, fmt.Errorf("unsupported ORPHEUS_AGENT_PURPOSE %q", purpose)
	}
}

func (a action) execute(task string, checkout *os.Root, sandbox string) error {
	switch a.name {
	case "add-file", "edit-file", "delete-file":
		return a.changeFile(checkout, task)
	case "done":
		return agent("done",
			"--commit-subject", "docs: simulate implementation for "+task,
			"--commit-body", "Apply the sandbox scenario for "+task+".",
			"--pr-description", "Record simulated notebook changes for "+task+".",
			"--technical-explanation", "Executed the configured sandbox actions for "+task+".")
	case "approve", "send-back":
		return agent("review", "verdict", a.name)
	case "open-thread":
		body, err := os.CreateTemp(sandbox, "thread-*.md")
		if err != nil {
			return err
		}
		defer func() { _ = os.Remove(body.Name()) }()
		_, err = body.WriteString(a.arg)
		if err := errors.Join(err, body.Close()); err != nil {
			return err
		}
		return agent("thread", "open", "--body-file", body.Name())
	case "sleep":
		d, err := time.ParseDuration(a.arg)
		if err != nil {
			return err
		}
		time.Sleep(d)
		return nil
	default:
		return fmt.Errorf("unsupported action %q", a.name)
	}
}

func agent(args ...string) error {
	cmd := exec.Command("orpheus", append([]string{"agent"}, args...)...)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func (a action) changeFile(checkout *os.Root, task string) error {
	flags := os.O_WRONLY | os.O_APPEND
	if a.name == "add-file" {
		flags |= os.O_CREATE | os.O_EXCL
	} else {
		info, err := checkout.Lstat(a.arg)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected a regular file: %q", a.arg)
		}
		if a.name == "delete-file" {
			return checkout.Remove(a.arg)
		}
	}
	file, err := checkout.OpenFile(a.arg, flags, 0o644)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "- Simulated implementation for %s\n", task)
	return errors.Join(err, file.Close())
}
