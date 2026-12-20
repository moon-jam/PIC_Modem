// Builds ModemBBS for Windows and for Macs (Apple silicon and Intel) into out/, on any of them:
//
//	go run ./tools/build
//
// The Mac programs go into .tar.gz files, which keep the executable bit. Go signs the Apple
// silicon one ad hoc, as macOS asks for, so nothing has to be done to it on the Mac.
package main

import (
	"archive/tar"
	"compress/gzip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func main() {
	for _, t := range []struct{ goos, arch, out string }{
		{"windows", "amd64", "ModemBBS.exe"},
		{"darwin", "arm64", "ModemBBS-mac-arm64.tar.gz"},
		{"darwin", "amd64", "ModemBBS-mac-intel.tar.gz"},
	} {
		out := filepath.Join("out", t.out)
		if err := build(t.goos, t.arch, out); err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", out, err)
			os.Exit(1)
		}
		fi, _ := os.Stat(out)
		fmt.Printf("%-36s %5.1f MB\n", out, float64(fi.Size())/1e6)
	}
}

func build(goos, arch, out string) error {
	if err := os.MkdirAll("out", 0o755); err != nil {
		return err
	}
	program := out
	if goos != "windows" {
		program = filepath.Join("out", "ModemBBS-"+goos+"-"+arch)
		defer os.Remove(program)
	}
	c := exec.Command("go", "build", "-trimpath", "-ldflags", "-s -w", "-o", program, ".")
	c.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+arch, "CGO_ENABLED=0")
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Run(); err != nil || program == out {
		return err
	}
	return pack(program, out)
}

func pack(program, out string) error {
	data, err := os.ReadFile(program)
	if err != nil {
		return err
	}
	f, err := os.Create(out)
	if err != nil {
		return err
	}
	defer f.Close()
	z := gzip.NewWriter(f)
	t := tar.NewWriter(z)
	if err := t.WriteHeader(&tar.Header{Name: "ModemBBS", Mode: 0o755, Size: int64(len(data)), ModTime: time.Now()}); err != nil {
		return err
	}
	if _, err := t.Write(data); err != nil {
		return err
	}
	if err := t.Close(); err != nil {
		return err
	}
	return z.Close()
}
