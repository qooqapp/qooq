package manifest

import (
	"fmt"
	"strings"
)

// SaysHowToBuild reports whether the manifest itself decides the build: a
// Dockerfile, a template, a context, or the process runtime's command or
// artifact. A manifest that only adds a database or an input says nothing
// about building, and must not be read as "build the root Dockerfile".
func (m *Manifest) SaysHowToBuild() bool {
	b := m.Build
	return b.Dockerfile != "" || b.Template != "" || b.Context != "" ||
		len(b.Command) > 0 || b.Artifact != "" || m.Requests.Runtime == "process"
}

// CompleteBuild fills in how to build a manifest that does not say, by running
// the same detection a repo with no qooq.yaml at all gets.
//
// Without it, adding a qooq.yaml only to declare a database switched detection
// off: a Node app that deployed fine with no manifest failed the moment it got
// a `services:` block, because "no build: section" fell back to "build the
// Dockerfile at the root" — which a Node app does not have. Adding a database
// should not change how the app is built.
//
// Only the build, and the ports when the manifest declares none, are taken
// from detection: everything the manifest does say stays as written.
// publishPorts writes detected ports as "auto:<port>", for the callers that
// publish what they detect (see RenderOptions.PublishPorts).
//
// It returns the detection it used (nil when the manifest already said how to
// build), and an error naming the fix when detection finds nothing either.
func CompleteBuild(m *Manifest, dir, app, preferredDockerfile string, publishPorts bool) (*Detection, error) {
	if m.SaysHowToBuild() {
		return nil, nil
	}
	if app == "" {
		app = m.App
	}
	d, err := Detect(dir, app, preferredDockerfile)
	if err != nil {
		return nil, err
	}
	if d.Kind == "unknown" {
		return nil, NoBuildMethodError()
	}
	m.Build = d.Manifest.Build
	// The ports detection read off a Dockerfile's EXPOSE are left out: a
	// manifest that builds its root Dockerfile has always deployed with only
	// the ports it lists, and growing a port on upgrade would change what is
	// published for an app nobody touched.
	if d.Kind != "dockerfile" && len(m.Run.Ports) == 0 {
		for _, p := range d.Manifest.Run.Ports {
			if publishPorts {
				p = "auto:" + p
			}
			m.Run.Ports = append(m.Run.Ports, p)
		}
	}
	return d, nil
}

// NoBuildMethodError is what a manifest with no build: section gets when the
// repo has no Dockerfile and nothing detection recognizes. It names the fixes,
// because "Cannot locate specified Dockerfile" says what is missing but not
// that a one-line template would do.
func NoBuildMethodError() error {
	return fmt.Errorf("no build: section, and this project has no Dockerfile and no files qooq recognizes (package.json, go.mod, requirements.txt, index.html, …); add one of: a Dockerfile, `build: {dockerfile: path/to/Dockerfile}`, or `build: {template: <name>}` (available: %s)",
		strings.Join(TemplateNames(), ", "))
}
