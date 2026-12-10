package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"

	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/guard"
	"github.com/mnohe/aplec/internal/processutil"
)

func guardCommand(words []string, opts options, in io.Reader, out io.Writer) error {
	if len(words) > 1 || len(words) == 1 && words[0] != "staged" {
		return fmt.Errorf("guard [staged] checks --file FILE (or stdin); staged requires --source PRODUCT")
	}
	snapshot, err := core.ReadSnapshot(opts.get("store"))
	if err != nil {
		return err
	}
	var data []byte
	if len(words) == 1 {
		if opts.get("source") == "" {
			return fmt.Errorf("guard staged requires --source PRODUCT")
		}
		command := exec.CommandContext(context.Background(), "git", "-C", opts.get("source"), "diff", "--cached", "--no-ext-diff", "--no-textconv", "--unified=0", "--")
		processutil.HideWindow(command)
		data, err = command.Output()
		if err == nil {
			data = []byte(guard.AddedContent(string(data)))
		}
	} else {
		if name := opts.get("file"); name != "" && name != "-" {
			file, e := os.Open(name)
			if e != nil {
				return e
			}
			defer file.Close()
			in = file
		}
		data, err = io.ReadAll(io.LimitReader(in, (8<<20)+1))
	}
	if err != nil {
		return err
	}
	if len(data) > 8<<20 {
		return fmt.Errorf("guard input exceeds 8 MiB")
	}
	var references []string
	for id, task := range snapshot.Tasks {
		references = append(references, id, snapshot.TaskReference(task))
	}
	for id := range snapshot.IssuedTaskIDs {
		references = append(references, id)
	}
	findings := guard.Check(string(data), references)
	if err := encode(out, map[string]any{"allowed": len(findings) == 0, "findings": findings}); err != nil {
		return err
	}
	if len(findings) != 0 {
		return fmt.Errorf("product content contains task-store references")
	}
	return nil
}
