package backend

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/otinstaller/otinstaller/internal/registry"
	"github.com/otinstaller/otinstaller/internal/state"
)

// docker runs a tool from a container image. It is the fallback for tools
// with no native build for the user's platform.
type docker struct{ env *Env }

func (d *docker) bin() (string, error) {
	p, err := d.env.LookPath("docker")
	if err != nil {
		return "", errors.New("docker is not installed or not on PATH; install Docker Desktop or Docker Engine, then try again")
	}
	return p, nil
}

func (d *docker) Install(ctx context.Context, t *registry.Tool, m *registry.Method, version string) (*state.Installed, error) {
	bin, err := d.bin()
	if err != nil {
		return nil, err
	}
	tag := m.Tag
	if tag == "" {
		tag = "{version}"
	}
	ref := m.Image + ":" + registry.Expand(tag, version)
	if err := d.env.Run(ctx, nil, bin, "pull", ref); err != nil {
		return nil, fmt.Errorf("docker pull %s: %w", ref, err)
	}
	return &state.Installed{
		Name:    t.Name,
		Version: version,
		Method:  registry.Docker,
		Image:   ref,
		RunArgs: m.RunArgs,
	}, nil
}

func (d *docker) Remove(ctx context.Context, inst *state.Installed) error {
	bin, err := d.bin()
	if err != nil {
		return err
	}
	return d.env.Run(ctx, nil, bin, "rmi", inst.Image)
}

func (d *docker) Command(inst *state.Installed, args []string) (*exec.Cmd, error) {
	bin, err := d.bin()
	if err != nil {
		return nil, err
	}
	return exec.Command(bin, d.runArgs(inst, args)...), nil
}

// runArgs builds the `docker run` argument list.
func (d *docker) runArgs(inst *state.Installed, args []string) []string {
	out := []string{"run", "--rm", "-i"}
	if d.env.Interactive {
		out = append(out, "-t")
	}
	cwd, _ := os.Getwd()
	for _, a := range inst.RunArgs {
		out = append(out, strings.ReplaceAll(a, "{cwd}", cwd))
	}
	out = append(out, inst.Image)
	return append(out, args...)
}

// Latest is not resolved for images; they follow the registry's pin.
func (d *docker) Latest(context.Context, *registry.Method) (string, error) { return "", nil }
