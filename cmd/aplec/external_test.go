package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestExternalHelperProcess(t *testing.T) {
	if os.Getenv("APLEC_TEST_EXTERNAL") != "1" {
		return
	}
	if os.Getenv("APLEC_TEST_EXTERNAL_QUEUE") == "1" &&
		!slices.Equal(os.Args[2:], []string{"--", "ABCD-1234", "--before", "JKYX-453A"}) {
		fmt.Fprintln(os.Stderr, "unexpected queue arguments", os.Args[2:])
		os.Exit(8)
	}
	input, _ := io.ReadAll(os.Stdin)
	fmt.Fprintf(os.Stdout, "output:%s", input)
	fmt.Fprint(os.Stderr, "child error")
	os.Exit(7)
}

func TestExternalCommandUsesSiblingAndPreservesStreamsAndExit(t *testing.T) {
	dir := t.TempDir()
	name := "aplec-worker"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	path := filepath.Join(dir, name)
	out, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	resolved, err := externalPath("worker", dir)
	if err != nil || resolved != path {
		t.Fatalf("wrong sibling: %s %v", resolved, err)
	}
	t.Setenv("APLEC_TEST_EXTERNAL", "1")
	var stdout, stderr bytes.Buffer
	err = runExternalFrom("worker", []string{"-test.run=^TestExternalHelperProcess$"}, bytes.NewBufferString("input"), &stdout, &stderr, dir)
	var status *externalExitError
	if !errors.As(err, &status) || status.ExitCode() != 7 || stdout.String() != "output:input" || stderr.String() != "child error" {
		t.Fatalf("external command lost streams/status: %q %q %v", stdout.String(), stderr.String(), err)
	}
}

func TestWorkerForwardsArgumentsToExternalCommand(t *testing.T) {
	dir := t.TempDir()
	name := "aplec-worker"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0755)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err = out.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("APLEC_TEST_EXTERNAL", "1")
	t.Setenv("APLEC_TEST_EXTERNAL_QUEUE", "1")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout bytes.Buffer
	err = run([]string{"worker", "-test.run=^TestExternalHelperProcess$", "--", "ABCD-1234", "--before", "JKYX-453A"},
		bytes.NewBufferString("queue input"), &stdout)
	var status *externalExitError
	if !errors.As(err, &status) || status.ExitCode() != 7 || stdout.String() != "output:queue input" {
		t.Fatalf("queue did not reach external command: %q %v", stdout.String(), err)
	}
}
