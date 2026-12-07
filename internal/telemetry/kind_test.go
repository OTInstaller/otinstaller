package telemetry

import (
	"errors"
	"fmt"
	"os/exec"
	"testing"
)

// step is an error that names its own kind and the step it failed at, as
// the install code's errors do.
type step struct {
	kind, at string
	err      error
}

func (s *step) Error() string       { return "it failed: " + s.err.Error() }
func (s *step) Unwrap() error       { return s.err }
func (s *step) ErrorKind() string   { return s.kind }
func (s *step) ChainDetail() string { return s.at }

// The same failure has to be the same kind every time. In 0.6.0 a build
// that failed was "network" when uv had printed "Downloading numpy" on the
// way, and "subprocess" when numpy was already in uv's cache.
func TestKindDoesNotReadWhatAnotherProgramPrinted(t *testing.T) {
	exit := &exec.ExitError{}
	for _, out := range []string{
		"Downloading numpy (12.1MiB)\n  x Failed to build pandas",
		"  x Failed to build pandas",
		"error: http 502 while fetching",
		"package foo is not installed",
		"the signature is wrong",
		"interrupted",
		"operation timed out",
		`unknown tool "x"`,
	} {
		err := fmt.Errorf("installing sherlock: uv tool install failed (%w):\n%s", exit, out)
		if got := Kind(err); got != "subprocess" {
			t.Errorf("Kind = %q for a failed program that printed %q; want subprocess", got, out)
		}
	}
}

func TestKindBelievesAnErrorThatNamesItsOwn(t *testing.T) {
	exit := &exec.ExitError{}
	err := fmt.Errorf("installing sherlock: %w", &step{kind: "build_failed", at: "uv-tool-install", err: exit})
	if got := Kind(err); got != "build_failed" {
		t.Errorf("Kind = %q; want build_failed", got)
	}
	if got := ErrorChain(err); got != "*telemetry.step:uv-tool-install>*exec.ExitError:-1" {
		t.Errorf("ErrorChain = %q", got)
	}
	// What the user typed can be in the message of a usage error; the kind
	// does not depend on it.
	typed := &step{kind: "usage", err: errors.New(`"download the signature" is not a username ot can scan`)}
	if got := Kind(typed); got != "usage" {
		t.Errorf("Kind = %q; want usage", got)
	}
	// A kind or a step that is not a plain word of ot's is not passed on.
	odd := &step{kind: "Jane Doe", at: "/home/jane", err: errors.New("x")}
	if got := Kind(odd); got != "Error" {
		t.Errorf("Kind = %q for a kind that is not a word", got)
	}
	if got := ErrorChain(odd); got != "*telemetry.step" {
		t.Errorf("ErrorChain = %q for a step that is not a word", got)
	}
}
