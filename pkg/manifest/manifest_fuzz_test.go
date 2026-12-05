package manifest

import "testing"

// FuzzParse: qooq.yaml comes from the project being deployed, so Parse sees
// whatever a repository contains. It may refuse anything; it must not panic,
// and what it accepts must be a manifest it would accept again.
func FuzzParse(f *testing.F) {
	for _, seed := range []string{
		"version: 1\napp: web\n",
		"version: 1\napp: web\nrun:\n  ports: [\"auto:8080\"]\n",
		"version: 1\napp: web\nservices:\n  db:\n    type: postgres\n",
		"version: 1\napp: web\nrequests:\n  memory: 128Mi\n  cpu: 0.5\n",
		"version: 1\napp: web\nrun:\n  volumes: [\"data:/var/lib/data\"]\n  files: [\"conf/app.ini:/etc/app.ini\"]\n",
		"version: 1\napp: &a web\nb: *a\n",
		"{",
		"",
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		m, err := Parse(data)
		if err != nil || m == nil {
			return
		}
		if _, err := Parse(data); err != nil {
			t.Fatalf("accepted once, refused the second time: %v", err)
		}
	})
}
