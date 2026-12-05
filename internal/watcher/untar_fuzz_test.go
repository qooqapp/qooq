package watcher

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// FuzzExtractUpload feeds archives with arbitrary entry names, link targets
// and types to the code that unpacks what `qooq deploy` uploads. Whatever the
// archive, and whether or not extraction succeeds, nothing may land outside
// the destination and no link may lead out of it: the upload is the one input
// a remote caller fully controls.
func FuzzExtractUpload(f *testing.F) {
	for _, seed := range []struct {
		name, link string
		typ        byte
		body       string
	}{
		{"app.py", "", tar.TypeReg, "print(1)"},
		{"../escape", "", tar.TypeReg, "x"},
		{"/abs", "", tar.TypeReg, "x"},
		{"a/../../b", "", tar.TypeReg, "x"},
		{"link", "../../etc", tar.TypeSymlink, ""},
		{"link", "/etc/passwd", tar.TypeSymlink, ""},
		{"hard", "../x", tar.TypeLink, ""},
		{"dir/", "", tar.TypeDir, ""},
		{"a\x00b", "", tar.TypeReg, "x"},
	} {
		f.Add(seed.name, seed.link, seed.typ, []byte(seed.body), "second", "", byte(tar.TypeReg))
	}
	f.Fuzz(func(t *testing.T, name, link string, typ byte, body []byte, name2, link2 string, typ2 byte) {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		for _, e := range []struct {
			name, link string
			typ        byte
			body       []byte
		}{{name, link, typ, body}, {name2, link2, typ2, nil}} {
			hdr := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: e.typ, Mode: 0o644}
			if e.typ == tar.TypeReg || e.typ == tar.TypeRegA { //nolint:staticcheck
				hdr.Size = int64(len(e.body))
			}
			if tw.WriteHeader(hdr) != nil {
				return // not representable as a tar entry at all
			}
			if hdr.Size > 0 {
				_, _ = tw.Write(e.body)
			}
		}
		_ = tw.Close()
		_ = gz.Close()

		parent := t.TempDir()
		dest := filepath.Join(parent, "dest")
		if err := os.Mkdir(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		_, _ = extractUpload(bytes.NewReader(buf.Bytes()), dest)

		// Nothing next to dest: an escape would have to land somewhere
		// outside it, and the parent is the nearest place.
		names, _ := os.ReadDir(parent)
		for _, n := range names {
			if n.Name() != "dest" {
				t.Fatalf("archive %q/%q wrote %q outside the destination", name, name2, n.Name())
			}
		}
		// And every link inside leads to somewhere inside.
		realDest, _ := filepath.EvalSymlinks(dest)
		_ = filepath.Walk(dest, func(p string, info os.FileInfo, err error) error {
			if err != nil || info.Mode()&os.ModeSymlink == 0 {
				return nil
			}
			target, err := filepath.EvalSymlinks(p)
			if err != nil {
				return nil // dangling: leads nowhere, so nowhere outside
			}
			if target != realDest && !strings.HasPrefix(target, realDest+string(filepath.Separator)) {
				t.Fatalf("link %s leads outside the destination, to %s", p, target)
			}
			return nil
		})
	})
}
