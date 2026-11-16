package config

import (
	"strings"
	"testing"
)

// The container decides whether a model's command touches this machine, so the
// questions this file answers are the ones that decide it: what a section that says
// nothing means, and what a section that says something impossible is refused as.

func TestContainerDefaultsAreTheConfinement(t *testing.T) {
	cfg, err := loadWith(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Container
	// Off by default: an image the caller has not built would otherwise fail every
	// startup on a machine that never asked for a container.
	if c.Enabled {
		t.Fatal("Enabled = true, want the container to be opt-in")
	}
	if c.Image != "copher-sandbox:latest" {
		t.Fatalf("Image = %q, want the image deploy/container builds", c.Image)
	}
	if c.Network != "none" {
		t.Fatalf("Network = %q, want a command to reach nothing unless it is told to", c.Network)
	}
	if c.Memory != "4g" || c.CPUs != 2 || c.PidsLimit != 512 {
		t.Fatalf("limits = %+v, want ceilings on memory, cpu and processes", c)
	}
	// An unset user is not a guess at a name: the sandbox package turns it into the
	// caller's uid:gid, so files created in the mount keep their owner.
	if c.User != "" {
		t.Fatalf("User = %q, want it left for the platform default", c.User)
	}
	if c.Docker != "" {
		t.Fatalf("Docker = %q, want docker from PATH", c.Docker)
	}
	if c.ReadOnly || len(c.Env) != 0 || len(c.ExtraArgs) != 0 {
		t.Fatalf("container = %+v, want nothing extra asked for", c)
	}
}

func TestContainerSectionIsLayered(t *testing.T) {
	cfg, err := loadWith(t, `{"container":{"enabled":true,"image":"my:sandbox","docker":"/usr/local/bin/docker",
		"network":"bridge","memory":"1g","cpus":0.5,"pidsLimit":64,"user":"1001:1001","readOnly":true,
		"env":["PIP_CACHE_DIR=/tmp/pip"],"extraArgs":["--ulimit","fsize=1048576"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Container
	if !c.Enabled || c.Image != "my:sandbox" || c.Docker != "/usr/local/bin/docker" {
		t.Fatalf("container = %+v", c)
	}
	if c.Network != "bridge" || c.Memory != "1g" || c.CPUs != 0.5 || c.PidsLimit != 64 {
		t.Fatalf("container = %+v", c)
	}
	if c.User != "1001:1001" || !c.ReadOnly {
		t.Fatalf("container = %+v", c)
	}
	if strings.Join(c.Env, ",") != "PIP_CACHE_DIR=/tmp/pip" ||
		strings.Join(c.ExtraArgs, " ") != "--ulimit fsize=1048576" {
		t.Fatalf("container = %+v, want the lists read as they were written", c)
	}
}

func TestContainerFillsWhatItLeftBlank(t *testing.T) {
	// Blank is not "no limit": a section that writes "" or 0 gets the same ceiling as
	// one that writes nothing, so leaving a field out is not a way to ask for an
	// unbounded container.
	cfg, err := loadWith(t, `{"container":{"enabled":true,"network":"","memory":"","cpus":0,"pidsLimit":0}}`)
	if err != nil {
		t.Fatal(err)
	}
	c := cfg.Container
	if c.Network != "none" || c.Memory != "4g" || c.CPUs != 2 || c.PidsLimit != 512 {
		t.Fatalf("container = %+v, want the defaults in the empty fields", c)
	}
}

func TestContainerRefusesWhatItCannotRun(t *testing.T) {
	// The operator asked for isolation and the configuration cannot deliver it. That is
	// a load error rather than a warning, because the alternative is no container —
	// which is to say, the model's commands on the host.
	if _, err := loadWith(t, `{"container":{"enabled":true,"image":""}}`); err == nil {
		t.Fatal("an enabled container with no image must be refused")
	} else if !strings.Contains(err.Error(), "container.image") {
		t.Fatalf("err = %v, want it to name the field", err)
	}
	cases := []struct{ body, want string }{
		{`{"container":{"enabled":true,"image":"x","cpus":-1}}`, "container.cpus"},
		{`{"container":{"enabled":true,"image":"x","pidsLimit":-2}}`, "container.pidsLimit"},
		// Whitespace is not an image name.
		{`{"container":{"enabled":true,"image":"   "}}`, "container.image"},
	}
	for _, c := range cases {
		if _, err := loadWith(t, c.body); err == nil {
			t.Errorf("%s: must be refused", c.body)
		} else if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to name %q", c.body, err, c.want)
		}
	}
	// Switched off, none of it is a promise, so a broken value is not a reason to
	// refuse to start: an image is only required of someone who means to run one.
	cfg, err := loadWith(t, `{"container":{"enabled":false,"image":"","cpus":-1,"pidsLimit":-1}}`)
	if err != nil {
		t.Fatalf("an off container asks for nothing, so it cannot be wrong: %v", err)
	}
	if cfg.Container.Enabled {
		t.Fatal("Enabled = true on a section that says off")
	}
}

func TestContainerEnvironmentOverrides(t *testing.T) {
	// The switches a person reaches for on the command line, in front of what the
	// files say: try the sandbox without editing a config a project shares.
	t.Setenv("COPHER_CONTAINER", "1")
	t.Setenv("COPHER_CONTAINER_IMAGE", "scratch")
	cfg, err := loadWith(t, `{"container":{"enabled":false,"image":"copher-sandbox:latest"}}`)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.Container.Enabled || cfg.Container.Image != "scratch" {
		t.Fatalf("container = %+v, want the environment to win", cfg.Container)
	}
	// The boolean is the loose one the other environment switches use, and anything
	// that does not say yes says no.
	for _, on := range []string{"1", "true", "TRUE", " on ", "yes", "Yes"} {
		t.Setenv("COPHER_CONTAINER", on)
		cfg, err := loadWith(t, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Container.Enabled {
			t.Errorf("COPHER_CONTAINER=%q did not turn the container on", on)
		}
	}
	for _, off := range []string{"0", "false", "off", "no", ""} {
		t.Setenv("COPHER_CONTAINER", off)
		cfg, err := loadWith(t, `{}`)
		if err != nil {
			t.Fatal(err)
		}
		// An empty variable sets nothing at all, so it must not read as a refusal
		// either: what the files said is what stands.
		if cfg.Container.Enabled {
			t.Errorf("COPHER_CONTAINER=%q turned the container on", off)
		}
	}
	// An override that cannot work is still refused. Naming an image is not enough to
	// make a daemon exist — that check is the sandbox package's at startup — but a
	// switch that leaves no image is a configuration error, not a fallback.
	t.Setenv("COPHER_CONTAINER", "1")
	t.Setenv("COPHER_CONTAINER_IMAGE", "  ")
	if _, err := loadWith(t, `{"container":{"image":""}}`); err == nil {
		t.Fatal("an override that leaves no image must be refused")
	}
}
