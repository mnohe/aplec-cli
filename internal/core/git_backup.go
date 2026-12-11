package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func backupGit(source, target, storeID, productID string) error {
	root, err := dedicatedRoot(context.Background(), source)
	if err != nil {
		return err
	}
	lock, err := lockPublication(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	authority, _, _, err := loadAuthority(context.Background(), root)
	if err != nil {
		return err
	}
	if storeID != "" && (authority.Snapshot.StoreID != storeID || authority.Snapshot.ProductID != productID) {
		return fmt.Errorf("store identity changed")
	}
	format, err := gitText(context.Background(), root, "rev-parse", "--show-object-format")
	if err != nil {
		return err
	}
	data, err := gitRun(context.Background(), root, gitOptions{Limit: maxPortableBackupBytes * 3 / 4}, "bundle", "create", "-", "--all")
	if err != nil {
		return err
	}
	sum := sha256.Sum256(data)
	return writeBackup(target, backup{Format: "aplec-backup/1", ObjectFormat: format, GitBundle: data, BundleSHA256: hex.EncodeToString(sum[:])})
}

// unpackBackup restores objects and refs into a private, initially empty Git
// repository. It neither contacts remotes nor executes anything from the tree.
func unpackBackup(root string, b backup) error {
	if b.ObjectFormat != "sha1" && b.ObjectFormat != "sha256" {
		return fmt.Errorf("unsupported Git object format")
	}
	if _, err := gitRun(context.Background(), root, gitOptions{}, "init", "-q", "--initial-branch=aplec", "--object-format="+b.ObjectFormat); err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Join(root, ".git"), "aplec-backup-*.bundle")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if _, err = file.Write(b.GitBundle); err != nil {
		file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, "bundle", "verify", name); err != nil {
		return err
	}
	refs, err := gitText(context.Background(), root, "bundle", "list-heads", name)
	if err != nil {
		return err
	}
	var updates strings.Builder
	foundAuthority := false
	for _, line := range strings.Split(refs, "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 {
			return fmt.Errorf("invalid bundle reference")
		}
		oid, ref := fields[0], fields[1]
		if ref == "HEAD" {
			continue
		}
		if !strings.HasPrefix(ref, "refs/") {
			return fmt.Errorf("invalid bundle reference namespace")
		}
		if _, err := gitText(context.Background(), root, "check-ref-format", ref); err != nil {
			return err
		}
		if len(oid) != 40 && len(oid) != 64 {
			return fmt.Errorf("invalid bundled object ID")
		}
		if _, err := hex.DecodeString(oid); err != nil {
			return err
		}
		if ref == AuthorityRef {
			foundAuthority = true
		}
		updates.WriteString("create " + ref + " " + oid + "\n")
	}
	if !foundAuthority {
		return fmt.Errorf("backup has no Aplec authority ref")
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, "bundle", "unbundle", name); err != nil {
		return err
	}
	if _, err = gitRun(context.Background(), root, gitOptions{Input: []byte(updates.String())}, "update-ref", "--no-deref", "--stdin"); err != nil {
		return err
	}
	if _, err = gitRun(context.Background(), root, gitOptions{}, "symbolic-ref", "HEAD", AuthorityRef); err != nil {
		return err
	}
	return writeInitializationGuard(root)
}

func inspectGitBackup(b backup) (Snapshot, error) {
	temporary, err := os.MkdirTemp("", "aplec-backup-audit-*")
	if err != nil {
		return Snapshot{}, err
	}
	defer os.RemoveAll(temporary)
	if err := unpackBackup(temporary, b); err != nil {
		return Snapshot{}, err
	}
	authority, _, _, err := loadAuthority(context.Background(), temporary)
	return authority.Snapshot, err
}
