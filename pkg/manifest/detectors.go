package manifest

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/template"

	"gopkg.in/yaml.v3"
)

// A custom project type teaches this machine's qooq a kind of project the
// built-in rules do not know, without changing qooq: a directory holding
// detector.yaml (which files mark the project, which port it serves) and
// Dockerfile.tmpl (how to build it, with the same variable rules as the
// built-in templates).
//
//	<detectors dir>/<name>/detector.yaml
//	<detectors dir>/<name>/Dockerfile.tmpl
//
// Only the machine's owner adds them. A repository never can: the directory
// is named by the watcher's configuration and nothing inside a clone is ever
// read as one. A repository that wants its own build already has a way to say
// so (a Dockerfile, or a qooq.yaml); letting it also carry detection rules
// would let it decide how the machine treats other repositories.
//
// A custom type is checked after a repo's own Dockerfile and before every
// built-in rule, so a company can replace how qooq builds, say, Ruby. One with
// the name of a built-in template replaces that template too, also for a
// qooq.yaml that names it.

// Detector is one custom project type.
type Detector struct {
	Name string
	// Dir is where it was loaded from, for messages.
	Dir   string
	Match DetectorMatch
	// Port is the container port the app serves, "" for a worker.
	Port string
	Note string
	// Vars are the template's variables and their defaults. As with the
	// built-in templates they are the complete list: a qooq.yaml naming a
	// variable not here is rejected.
	Vars map[string]string
	// Template is the Dockerfile.tmpl text.
	Template string
}

// DetectorMatch says which files mark the project, by path from the repo
// root. Every entry of All must exist and, when Any is non-empty, at least one
// of Any. An entry may be a glob ("*.csproj"). Only names are looked at, never
// what the files contain, the same rule the built-in detection follows.
type DetectorMatch struct {
	All []string `yaml:"all"`
	Any []string `yaml:"any"`
}

// DetectorError is a custom type that could not be loaded, and why. A broken
// one is skipped on its own; the rest still load.
type DetectorError struct {
	Name string
	Dir  string
	Err  error
}

func (e DetectorError) Error() string {
	return fmt.Sprintf("custom type %s (%s): %v", e.Name, e.Dir, e.Err)
}

// DetectorSet is the custom types found in one directory.
type DetectorSet struct {
	Dir string
	// Detectors are in matching order: the most specific (most files named)
	// first, then by name.
	Detectors []Detector
	Errors    []DetectorError
}

const (
	detectorFile     = "detector.yaml"
	detectorTemplate = "Dockerfile.tmpl"
	// Both are small hand-written files; anything larger is a mistake, and
	// these are read on every build.
	maxDetectorFileBytes = 64 << 10
)

var detectorName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

type detectorYAML struct {
	Name  string            `yaml:"name"`
	Match DetectorMatch     `yaml:"match"`
	Port  yaml.Node         `yaml:"port"`
	Note  string            `yaml:"note"`
	Vars  map[string]string `yaml:"vars"`
}

// LoadDetectors reads every custom type under dir. A directory that does not
// exist is an empty set, not an error: it is where they go once someone adds
// one. Only a dir that exists and cannot be read is an error.
func LoadDetectors(dir string) (*DetectorSet, error) {
	set := &DetectorSet{Dir: dir}
	if dir == "" {
		return set, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return set, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read custom types in %s: %w", dir, err)
	}
	// The directory itself may be a link (to another disk, say); the check
	// is then about where it leads, which is what will be read.
	if err := checkOwnerOnly(dir, true); err != nil {
		// The whole directory is suspect, not one type in it: whoever can
		// write here can add a type as easily as change one.
		return nil, fmt.Errorf("custom types in %s are not loaded: %w", dir, err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		sub := filepath.Join(dir, e.Name())
		if e.Type()&fs.ModeSymlink != 0 {
			// Said, not skipped: a type someone believes is active and is
			// silently absent deploys repos the wrong way. Not followed,
			// because the owner check would then be about the link's target,
			// which can be anywhere and belong to anyone.
			set.Errors = append(set.Errors, DetectorError{Name: e.Name(), Dir: sub,
				Err: fmt.Errorf("is a symbolic link; put the type's directory itself here")})
			continue
		}
		if !e.IsDir() {
			continue
		}
		d, err := loadDetector(sub, e.Name())
		if err != nil {
			set.Errors = append(set.Errors, DetectorError{Name: e.Name(), Dir: sub, Err: err})
			continue
		}
		set.Detectors = append(set.Detectors, d)
	}
	sort.SliceStable(set.Detectors, func(i, j int) bool {
		a, b := set.Detectors[i], set.Detectors[j]
		if sa, sb := a.specificity(), b.specificity(); sa != sb {
			return sa > sb
		}
		return a.Name < b.Name
	})
	return set, nil
}

func (d Detector) specificity() int {
	n := len(d.Match.All)
	if len(d.Match.Any) > 0 {
		n++
	}
	return n
}

// CheckDetectorName reports a name that cannot be a custom type's: it is
// the directory's name and the build.template value, so lowercase letters,
// digits and dashes, at most 40.
func CheckDetectorName(name string) error {
	if !detectorName.MatchString(name) {
		return fmt.Errorf("a custom type's name must be lowercase letters, digits and dashes (at most 40), got %q", name)
	}
	return nil
}

func loadDetector(dir, name string) (Detector, error) {
	d := Detector{Name: name, Dir: dir}
	if err := CheckDetectorName(name); err != nil {
		return d, fmt.Errorf("the directory name is the type's name: %w", err)
	}
	if err := checkOwnerOnly(dir, false); err != nil {
		return d, err
	}
	raw, err := readSmallFile(filepath.Join(dir, detectorFile))
	if err != nil {
		return d, err
	}
	var y detectorYAML
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&y); err != nil {
		return d, fmt.Errorf("%s: %w", detectorFile, err)
	}
	if y.Name != "" && y.Name != name {
		return d, fmt.Errorf("%s says name: %s but the directory is %s; the directory name is the type's name", detectorFile, y.Name, name)
	}
	d.Match, d.Note, d.Vars = y.Match, y.Note, y.Vars
	// The note is written into the generated qooq.yaml as a comment; a line
	// break in it would end the comment and add manifest fields.
	if err := checkTemplateValue("note", d.Note); err != nil {
		return d, fmt.Errorf("%s: %w", detectorFile, err)
	}
	if err := checkMatch(d.Match); err != nil {
		return d, fmt.Errorf("%s: %w", detectorFile, err)
	}
	if y.Port.Kind != 0 {
		p, err := strconv.Atoi(y.Port.Value)
		if y.Port.Kind != yaml.ScalarNode || err != nil || p < 1 || p > 65535 {
			return d, fmt.Errorf("%s: port must be a number from 1 to 65535", detectorFile)
		}
		d.Port = strconv.Itoa(p)
	}
	if d.Vars == nil {
		d.Vars = map[string]string{}
	}
	// The built-in templates all read their port as a variable; doing the
	// same here means a Dockerfile.tmpl can EXPOSE {{.port}} without the
	// author having to say the number twice.
	if _, ok := d.Vars["port"]; !ok && d.Port != "" {
		d.Vars["port"] = d.Port
	}
	for k, v := range d.Vars {
		if err := checkTemplateValue(k, v); err != nil {
			return d, fmt.Errorf("%s: vars: %w", detectorFile, err)
		}
	}
	// Replacing a built-in template replaces it for every project that names
	// it, deployed ones included, and their qooq.yaml files may set any of the
	// built-in's variables. Without all of them those builds would start
	// failing on a variable that "does not exist".
	if builtin, ok := templateDefaults[name]; ok {
		var missing []string
		for k := range builtin {
			if _, ok := d.Vars[k]; !ok {
				missing = append(missing, k)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return d, fmt.Errorf("%s: it replaces the built-in %s template, so it must keep all of that template's variables (projects may set them); missing: %s",
				detectorFile, name, strings.Join(missing, ", "))
		}
	}
	tmpl, err := readSmallFile(filepath.Join(dir, detectorTemplate))
	if err != nil {
		return d, err
	}
	d.Template = string(tmpl)
	// Rendering once with the defaults is what finds a {{.misspelled}}
	// variable now, rather than in the first build that uses this type.
	if _, err := renderTemplateText(d.Template, d.Vars); err != nil {
		return d, fmt.Errorf("%s: %w", detectorTemplate, err)
	}
	if d.Note == "" {
		d.Note = describeMatch(d.Match)
	}
	return d, nil
}

func checkMatch(m DetectorMatch) error {
	if len(m.All) == 0 && len(m.Any) == 0 {
		return fmt.Errorf("match: needs at least one file under all: or any:, or it would claim every repo")
	}
	for _, p := range append(append([]string{}, m.All...), m.Any...) {
		if p == "" || !filepath.IsLocal(filepath.FromSlash(p)) {
			return fmt.Errorf("match: %q must be a path inside the repo", p)
		}
		if _, err := filepath.Match(p, ""); err != nil {
			return fmt.Errorf("match: %q: %w", p, err)
		}
	}
	return nil
}

func describeMatch(m DetectorMatch) string {
	var parts []string
	if len(m.All) > 0 {
		parts = append(parts, strings.Join(m.All, " and "))
	}
	if len(m.Any) > 0 {
		parts = append(parts, "one of "+strings.Join(m.Any, ", "))
	}
	return strings.Join(parts, ", plus ")
}

func readSmallFile(path string) ([]byte, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%s is missing", filepath.Base(path))
		}
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		// A symbolic link lands here too, deliberately: see LoadDetectors.
		return nil, fmt.Errorf("%s is not a regular file (a symbolic link is not accepted)", filepath.Base(path))
	}
	if fi.Size() > maxDetectorFileBytes {
		return nil, fmt.Errorf("%s is larger than %d KiB", filepath.Base(path), maxDetectorFileBytes>>10)
	}
	if err := checkOwnerOnly(path, false); err != nil {
		return nil, err
	}
	return os.ReadFile(path)
}

// checkOwnerOnly refuses a path someone else could change, for the reason ssh
// refuses such a ~/.ssh: a template here decides what runs during every build
// that uses it, so someone else's write access would be theirs too. That is
// two conditions: it belongs to this user (or root), and neither group nor
// others may write it. follow says whether a symbolic link is checked where it
// leads; otherwise the link itself is checked, and the callers that pass false
// refuse links anyway.
func checkOwnerOnly(path string, follow bool) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	stat := os.Lstat
	if follow {
		stat = os.Stat
	}
	fi, err := stat(path)
	if err != nil {
		return err
	}
	if uid, ok := fileOwner(fi); ok && uid != 0 && uid != uint32(os.Getuid()) {
		return fmt.Errorf("%s belongs to another user (uid %d)", path, uid)
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("%s can be written by other users (mode %v); run chmod go-w on it", path, fi.Mode().Perm())
	}
	return nil
}

// Matches reports whether the repo at dir is this type.
func (d Detector) Matches(dir string) bool {
	for _, p := range d.Match.All {
		if !globExists(dir, p) {
			return false
		}
	}
	if len(d.Match.Any) == 0 {
		return true
	}
	for _, p := range d.Match.Any {
		if globExists(dir, p) {
			return true
		}
	}
	return false
}

func globExists(dir, pattern string) bool {
	matches, err := filepath.Glob(filepath.Join(dir, filepath.FromSlash(pattern)))
	return err == nil && len(matches) > 0
}

// --- the set this process uses ------------------------------------------------

var (
	localMu  sync.RWMutex
	localSet = &DetectorSet{}
)

// UseDetectors makes set the custom types Detect, Parse and the template
// functions see from now on. A process loads its directory and calls this
// (the watcher before every build, so a type added or edited takes effect
// without a restart). nil clears it.
func UseDetectors(set *DetectorSet) {
	if set == nil {
		set = &DetectorSet{}
	}
	localMu.Lock()
	localSet = set
	localMu.Unlock()
}

// CurrentDetectors is the set in use.
func CurrentDetectors() *DetectorSet {
	localMu.RLock()
	defer localMu.RUnlock()
	return localSet
}

func (s *DetectorSet) lookup(name string) (Detector, bool) {
	for _, d := range s.Detectors {
		if d.Name == name {
			return d, true
		}
	}
	return Detector{}, false
}

// detectCustom runs the custom types against dir; the first match wins.
func detectCustom(dir string, d *Detection) bool {
	for _, c := range CurrentDetectors().Detectors {
		if !c.Matches(dir) {
			continue
		}
		d.Kind = c.Name
		d.note("%s", c.Note)
		// Not the directory: qooq init writes this into a file people commit,
		// and a home path says more about the machine than the reader needs.
		d.note("using this machine's custom type %s (qooq detector ls)", c.Name)
		d.Manifest.Build.Template = c.Name
		if c.Port != "" {
			d.Manifest.Run.Ports = []string{c.Port}
		}
		return true
	}
	return false
}

// RenderTemplate renders the build.template called name, custom or built-in,
// with vars over its defaults. builtin supplies a built-in template's text
// (the Dockerfiles stay embedded in the watcher, which pkg/ cannot import);
// it is not called for a custom type.
//
// It checks and renders against one snapshot of the custom types: the watcher
// reloads them from several workers, and validating vars against one set and
// rendering from another would let through exactly what the check refuses.
func RenderTemplate(name string, vars map[string]string, builtin func(name string) (string, error)) (string, error) {
	set := CurrentDetectors()
	if err := checkTemplateIn(set, name, vars); err != nil {
		return "", err
	}
	var text string
	var defaults map[string]string
	if c, ok := set.lookup(name); ok {
		text, defaults = c.Template, c.Vars
	} else {
		t, err := builtin(name)
		if err != nil {
			return "", err
		}
		text, defaults = t, templateDefaults[name]
	}
	merged := maps.Clone(defaults)
	if merged == nil {
		merged = map[string]string{}
	}
	maps.Copy(merged, vars)
	return renderTemplateText(text, merged)
}

// renderTemplateText executes a Dockerfile template against vars.
//
// missingkey=error is deliberate: vars is a plain map, and text/template's
// default for a missing key is to render the literal "<no value>". For a
// Dockerfile that is the difference between a build failure the operator can
// act on and an image like `FROM golang:<no value>-alpine` that may still build
// something, just not what was intended.
func renderTemplateText(text string, vars map[string]string) (string, error) {
	tmpl, err := template.New("dockerfile").Option("missingkey=error").Parse(text)
	if err != nil {
		return "", fmt.Errorf("parse template: %w", err)
	}
	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, vars); err != nil {
		return "", fmt.Errorf("execute template: %w", err)
	}
	return buf.String(), nil
}

// checkTemplateValue refuses a variable value with a line break or another
// control character. Values are pasted into a Dockerfile, and one carrying a
// newline adds instructions of its own. That gains a repository nothing it
// could not do with its own Dockerfile, but a template's author reasonably
// expects "ruby_version" to be a version and not three more RUN lines.
//
// A trailing backslash is refused for the same reason: in a Dockerfile it
// continues the line, swallowing the template's next instruction.
func checkTemplateValue(key, v string) error {
	for _, r := range v {
		if (r < 0x20 && r != '\t') || r == 0x7f {
			return fmt.Errorf("%s: the value may not contain line breaks or control characters", key)
		}
	}
	if strings.HasSuffix(v, "\\") {
		return fmt.Errorf("%s: the value may not end with a backslash (it would join the next Dockerfile line)", key)
	}
	return nil
}
