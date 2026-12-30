package runner

import (
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestInteractiveStreamsAndExit(t *testing.T) {
	bin := t.TempDir()
	const script = `#!/bin/sh
case "$1" in
 create) echo cid ;;
 start) [ "$4" = cid ] || exit 2
 read -r line
 echo "$line"
 echo diagnostic >&2
 exit 7 ;;
 *) exit 3 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	j, err := StartInteractive(InteractiveSpec{ID: "test", Image: "fake", Workdir: "/"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(j.Stdin, "payload\n"); err != nil {
		t.Fatal(err)
	}
	if err := j.Stdin.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(j.Stdout)
	if err != nil {
		t.Fatal(err)
	}
	diag, err := io.ReadAll(j.Stderr)
	if err != nil {
		t.Fatal(err)
	}
	if code := j.Wait(); code != 7 || string(out) != "payload\n" || string(diag) != "diagnostic\n" {
		t.Fatalf("exit %d stdout %q stderr %q", code, out, diag)
	}
}
