package core

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
)

// IDReconciliation contains the issued identities from an observed recovery
// source. Migrations, tasks and other source records are outside this operation.
type IDReconciliation struct {
	SourceStoreID      string          `json:"source_store_id"`
	SourceProductID    string          `json:"source_product_id"`
	SourceRevision     int64           `json:"source_revision"`
	SourceRef          string          `json:"source_ref"`
	SourceCommit       string          `json:"source_commit"`
	SourceBackupSHA256 string          `json:"source_backup_sha256,omitempty"`
	IssuedTaskIDs      map[string]bool `json:"issued_task_ids"`
}

func validRecoveryCommit(id string) bool {
	if len(id) != 40 && len(id) != 64 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && id == strings.ToLower(id) && strings.Trim(id, "0") != ""
}

// ReadRecoveryIDs reads the issued identities from a retained canonical backup.
// The supplied commit is an immediate observation guard against the authority
// retained by the bundle, rather than an operator-asserted historical identity.
func ReadRecoveryIDs(r io.Reader, sourceCommit string) (IDReconciliation, error) {
	if !validRecoveryCommit(sourceCommit) {
		return IDReconciliation{}, fmt.Errorf("a full source authority commit is required")
	}
	digest := sha256.New()
	b, err := decodeBackup(io.TeeReader(r, digest))
	if err != nil {
		return IDReconciliation{}, err
	}
	snapshot, err := canonicalBackupSnapshot(b)
	if err != nil {
		return IDReconciliation{}, err
	}
	if snapshot.AuthorityCommit != sourceCommit {
		return IDReconciliation{}, fmt.Errorf("%w: expected source authority %s, found %s", ErrStale, sourceCommit, snapshot.AuthorityCommit)
	}
	source := recoveryIDs(snapshot, sourceCommit)
	source.SourceBackupSHA256 = hex.EncodeToString(digest.Sum(nil))
	return source, nil
}

// ObserveRecoveryIDs reads a committed source without opening it for mutation.
// The expected commit must match the observation supplying the ledgers.
func ObserveRecoveryIDs(path, expectedCommit string) (IDReconciliation, error) {
	if !validRecoveryCommit(expectedCommit) {
		return IDReconciliation{}, fmt.Errorf("a full source authority commit is required")
	}
	snapshot, err := ReadSnapshot(path)
	if err != nil {
		return IDReconciliation{}, err
	}
	if snapshot.AuthorityCommit != expectedCommit {
		return IDReconciliation{}, fmt.Errorf("%w: expected source authority %s, found %s", ErrStale, expectedCommit, snapshot.AuthorityCommit)
	}
	return recoveryIDs(snapshot, expectedCommit), nil
}

func recoveryIDs(snapshot Snapshot, sourceCommit string) IDReconciliation {
	reserveIDs(&snapshot)
	return IDReconciliation{
		SourceStoreID: snapshot.StoreID, SourceProductID: snapshot.ProductID,
		SourceRevision: snapshot.Revision, SourceRef: AuthorityRef, SourceCommit: sourceCommit,
		IssuedTaskIDs: snapshot.IssuedTaskIDs,
	}
}

func reconcileIssuedIDs(s *Snapshot, r Request) error {

	if r.ExpectedRevision == nil || r.ExpectedCommit == "" || strings.TrimSpace(r.Reason) == "" || r.IDReconciliation == nil {
		return fmt.Errorf("issued ID reconciliation requires expected_revision, expected_commit, reason and id_reconciliation")
	}
	source := r.IDReconciliation
	if source.SourceStoreID != s.StoreID || source.SourceProductID != s.ProductID {
		return fmt.Errorf("issued ID source has a different store or product identity")
	}
	if source.SourceRef != AuthorityRef || !validRecoveryCommit(source.SourceCommit) {
		return fmt.Errorf("issued ID source must identify a full commit on %s", AuthorityRef)
	}
	if digest := source.SourceBackupSHA256; digest != "" && (len(digest) != 64 || !validRecoveryCommit(digest)) {
		return fmt.Errorf("invalid source backup SHA-256")
	}
	if source.SourceRevision < s.Revision {
		return fmt.Errorf("issued ID source revision %d predates recovery revision %d", source.SourceRevision, s.Revision)
	}
	for _, task := range s.Tasks {
		if task.Claim != nil || task.State == "ongoing" {
			return fmt.Errorf("issued ID reconciliation requires a quiescent recovery store; task %s is claimed", task.ID)
		}
	}
	if source.IssuedTaskIDs == nil {
		return fmt.Errorf("issued ID source must include the task ledger")
	}
	if err := validateIDLedger(Snapshot{IssuedTaskIDs: source.IssuedTaskIDs}); err != nil {
		return err
	}
	for id := range source.IssuedTaskIDs {
		s.IssuedTaskIDs[id] = true
	}
	return nil
}

func recoveryIDSourceEvidence(source IDReconciliation) Evidence {
	summary := fmt.Sprintf("Issued IDs for store %s product %q on %s at revision %d",
		source.SourceStoreID, source.SourceProductID, source.SourceRef, source.SourceRevision)
	if source.SourceBackupSHA256 != "" {
		summary += fmt.Sprintf(" from Git bundle backup SHA-256 %s", source.SourceBackupSHA256)
	}
	return Evidence{
		Kind:      "recovery-source",
		Summary:   summary,
		Reference: source.SourceCommit,
	}
}

func recoveryIDFiles(original, rendered map[string]canonicalFile, operationID string) map[string]canonicalFile {
	// Recovery changes only metadata, histories and the new operation receipt.
	// Preserve every other retained file byte for byte.
	for path, prior := range original {
		if path == markerPath || strings.HasPrefix(path, "histories/") || path == receiptRecordPath(operationID) {
			continue
		}
		if _, exists := rendered[path]; exists {
			rendered[path] = prior
		}
	}
	return rendered
}
