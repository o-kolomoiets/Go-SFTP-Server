// SPDX-License-Identifier: Apache-2.0

package docs

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func compatibilityDoc(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "docs", "compatibility.md"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestCompatibilityEnv checks that docs/compatibility.md names every
// environment variable that gosftpd's code (tests aside) reads or sets for
// a hook, and no variable the code does not have.
func TestCompatibilityEnv(t *testing.T) {
	t.Parallel()

	name := regexp.MustCompile(`"(GOSFTPD_[A-Z_]+|SFTP_USERS|NOTIFY_SOCKET)[="]`) // "NAME" or "NAME="+value
	inCode := map[string]bool{}
	for _, dir := range []string{"cmd", "internal"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, m := range name.FindAllStringSubmatch(string(src), -1) {
				inCode[m[1]] = true
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(inCode) < 10 {
		t.Fatalf("found only %d variables in the code: %v", len(inCode), inCode)
	}

	doc := compatibilityDoc(t)
	for v := range inCode {
		if !strings.Contains(doc, "`"+v+"`") {
			t.Errorf("docs/compatibility.md does not name %s", v)
		}
	}
	for _, m := range regexp.MustCompile("`(GOSFTPD_[A-Z_]+)`").FindAllStringSubmatch(doc, -1) {
		if !inCode[m[1]] {
			t.Errorf("docs/compatibility.md names %s, which the code neither reads nor sets", m[1])
		}
	}
}

// TestCompatibilityImage checks the image's user, ports, entrypoint and
// command in packaging/docker/Dockerfile against docs/compatibility.md.
func TestCompatibilityImage(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile(filepath.Join(root, "packaging", "docker", "Dockerfile"))
	if err != nil {
		t.Fatal(err)
	}
	doc := compatibilityDoc(t)
	var found []string
	for line := range strings.Lines(string(b)) {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		var want []string
		switch fields[0] {
		case "USER":
			want = []string{"| The user | `" + fields[1] + "` |"}
		case "EXPOSE":
			for _, p := range fields[1:] {
				want = append(want, "`"+p+"`")
			}
		case "ENTRYPOINT":
			want = []string{"`" + strings.Trim(fields[1], `["]`) + "`, command"}
		case "CMD":
			want = []string{"command `" + strings.Trim(fields[1], `["]`) + "`"}
		default:
			continue
		}
		found = append(found, fields[0])
		for _, w := range want {
			if !strings.Contains(doc, w) {
				t.Errorf("Dockerfile has %q; docs/compatibility.md lacks %q", strings.TrimSpace(line), w)
			}
		}
	}
	slices.Sort(found)
	if want := []string{"CMD", "ENTRYPOINT", "EXPOSE", "USER"}; !slices.Equal(found, want) {
		t.Errorf("found %v in the Dockerfile, want one each of %v", found, want)
	}
}
