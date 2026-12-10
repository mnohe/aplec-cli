package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mnohe/aplec/internal/core"
)

func prepareIDReconciliation(r *core.Request, opts options, in io.Reader) error {
	if len(opts["store"]) != 1 {
		return fmt.Errorf("ids reconcile requires one recovery --store")
	}
	if strings.TrimSpace(r.OperationID) == "" || r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" {
		return fmt.Errorf("ids reconcile requires --operation-id, --expected-revision, --expected-commit and --reason")
	}
	path, file, commit := opts.get("source"), opts.get("file"), opts.get("source-commit")
	if (path == "") == (file == "") || commit == "" {
		return fmt.Errorf("ids reconcile requires --source-commit and exactly one of --source STORE or --file BACKUP")
	}
	var source core.IDReconciliation
	var err error
	if path != "" {
		source, err = core.ObserveRecoveryIDs(path, commit)
	} else {
		if file != "-" {
			backup, openErr := os.Open(file)
			if openErr != nil {
				return openErr
			}
			defer backup.Close()
			in = backup
		}
		source, err = core.ReadRecoveryIDs(in, commit)
	}
	if err != nil {
		return fmt.Errorf("read issued ID source: %w", err)
	}
	r.Action = "ids.reconcile"
	r.IDReconciliation = &source
	return nil
}
