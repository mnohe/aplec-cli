package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"

	"github.com/mnohe/aplec/internal/userdocument"
)

const SpecificationDirectory = "specs"
const ReconciliationRef = "refs/tags/aplec/spec-reconciled"

// SpecDeclaration is an authored index into files in the database itself.
// Governing contracts resolve from the same Git tree, without pinned copies.
type SpecDeclaration struct {
	ID           string            `json:"id"`
	Title        string            `json:"title"`
	EntryPoint   string            `json:"entry_point"`
	Constituents []string          `json:"constituents,omitempty"`
	Requirements []SpecRequirement `json:"requirements"`
	Governing    []string          `json:"governing,omitempty"`
}

type gitSpecRevision struct{ Commit, Tree string }

// SpecCommit guards a commit of the authored specs/ tree, without importing text
// into a coordination payload or assigning an unnecessary durable revision ID.
type SpecCommit struct {
	ExpectedContent string `json:"expected_content"`
}

// GitSpecifications is a read-only view of the one authoritative specs/ tree.
// Commit is an immediate Git observation; RevisionID is present only when a
// durable message identity already exists for that specification tree.
type GitSpecifications struct {
	ProductID  string                  `json:"product_id"`
	StoreID    string                  `json:"store_id"`
	Commit     string                  `json:"git_commit"`
	RevisionID string                  `json:"revision_id,omitempty"`
	Documents  map[string]SpecRevision `json:"documents"`
}

func ReadGitSpecifications(path, at string) (GitSpecifications, error) {
	root, err := dedicatedRoot(context.Background(), path)
	if err != nil {
		return GitSpecifications{}, err
	}
	authority, _, _, err := loadAuthority(context.Background(), root)
	if err != nil {
		return GitSpecifications{}, err
	}
	view := GitSpecifications{ProductID: authority.Snapshot.ProductID, StoreID: authority.Snapshot.StoreID, Commit: authority.Commit, Documents: map[string]SpecRevision{}}
	if at == "" {
		if validSpecRevisionID(authority.Snapshot.specificationRevision) {
			view.RevisionID = authority.Snapshot.specificationRevision
		}
		for id, spec := range authority.Snapshot.Specifications {
			if spec.Current != "" {
				view.Documents[id] = spec.Revisions[spec.Current]
			}
		}
		return view, nil
	}
	reader := authorityReader{}
	index, err := reader.specRevisions(context.Background(), root, nil)
	if err != nil {
		return view, err
	}
	if validSpecRevisionID(at) {
		where, ok := index[at]
		if !ok {
			return view, fmt.Errorf("specification revision ID is missing from Git history")
		}
		view.Commit, view.RevisionID = where.Commit, at
	} else {
		view.Commit, err = gitText(context.Background(), root, "rev-parse", "--verify", "--end-of-options", at+"^{commit}")
		if err != nil {
			return view, err
		}
		body, e := gitText(context.Background(), root, "show", "-s", "--format=%B", view.Commit)
		if e != nil {
			return view, e
		}
		view.RevisionID, _, err = specRevisionTrailer(body)
		if err != nil {
			return view, err
		}
	}
	files, err := reader.readTree(context.Background(), root, view.Commit, SpecificationDirectory)
	if err != nil {
		return view, err
	}
	reference := view.RevisionID
	if reference == "" {
		reference = "working"
	}
	view.Documents, err = documentsFromSpecFiles(files, reference)
	return view, err
}

func evaluateSpecFiles(s *Snapshot, files map[string]canonicalFile) error {
	documents, err := documentsFromSpecFiles(files, "working")
	if err != nil {
		return err
	}
	views := map[string]Specification{}
	for id, doc := range documents {
		views[id] = Specification{ID: id, Current: "working", Revisions: map[string]SpecRevision{"working": doc}}
	}
	s.Specifications = mergeSpecViews(views, s.Specifications)
	s.specificationRevision = "working"
	s.specificationTree = ""
	return nil
}

func evaluatedSpecLoader(s Snapshot, files map[string]canonicalFile) func(*Snapshot) error {
	return func(decoded *Snapshot) error {
		documents, err := documentsFromSpecFiles(specificationFiles(files), s.specificationRevision)
		if err != nil {
			return err
		}
		for id, doc := range documents {
			previous, ok := s.Specifications[id]
			if !ok || previous.Current != s.specificationRevision || SpecDigest(previous.Revisions[previous.Current]) != SpecDigest(doc) {
				return fmt.Errorf("rendered specification differs from the evaluated Git inputs")
			}
		}
		for id, spec := range s.Specifications {
			if spec.Current != "" {
				if _, exists := documents[id]; !exists {
					return fmt.Errorf("rendered specification is missing: %s", id)
				}
			}
		}
		decoded.Specifications = s.Specifications
		decoded.specificationRevision, decoded.specificationTree = s.specificationRevision, s.specificationTree
		decoded.ReconciledCommit = s.ReconciledCommit
		return nil
	}
}

func (r authorityReader) reconciliationTag(ctx context.Context, root string) (string, error) {
	if symbolic, err := r.text(ctx, root, "symbolic-ref", "-q", ReconciliationRef); err == nil && symbolic != "" {
		return "", fmt.Errorf("reconciliation tag must be direct")
	}
	raw, err := r.text(ctx, root, "for-each-ref", "--format=%(refname) %(objectname) %(objecttype)", ReconciliationRef)
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == ReconciliationRef {
			if len(fields) != 3 || fields[2] != "commit" {
				return "", fmt.Errorf("reconciliation marker must be a lightweight commit tag")
			}
			return fields[1], nil
		}
	}
	return "", nil
}

func validSpecRevisionID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	_, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	return err == nil && id == strings.ToLower(id)
}

func specRevisionTrailer(body string) (string, string, error) {
	var id, tree string
	for _, line := range strings.Split(body, "\n") {
		if value, ok := strings.CutPrefix(line, "Spec-Revision-ID: "); ok {
			if id != "" {
				return "", "", fmt.Errorf("duplicate Spec-Revision-ID trailer")
			}
			id = value
		}
		if value, ok := strings.CutPrefix(line, "Spec-Tree: "); ok {
			if tree != "" {
				return "", "", fmt.Errorf("duplicate Spec-Tree trailer")
			}
			tree = value
		}
	}
	if id == "" {
		return "", "", nil
	}
	if !validSpecRevisionID(id) || len(tree) != 40 && len(tree) != 64 {
		return "", "", fmt.Errorf("invalid durable specification revision trailers")
	}
	if _, err := hex.DecodeString(tree); err != nil || tree != strings.ToLower(tree) {
		return "", "", fmt.Errorf("invalid Spec-Tree trailer")
	}
	return id, tree, nil
}

// Git object IDs are used only while resolving a reference. Durable callers use
// the message ID; equivalent rebase occurrences must have identical spec trees.
//
// Each revision's declared tree is verified against its commit. All commits are
// resolved in one Git process rather than one per revision, which would make
// the cost grow with the specification history. trees remembers resolved
// commits so that a caller reading several histories verifies each only once;
// it may be nil.
func (r authorityReader) specRevisions(ctx context.Context, root string, trees map[string]string, history ...string) (map[string]gitSpecRevision, error) {
	if len(history) == 0 {
		history = []string{"--all"}
	}
	args := append([]string{"log", "--format=%H%x00%B%x00", "--grep=^Spec-Revision-ID:"}, history...)
	raw, err := r.run(ctx, root, nil, args...)
	if err != nil {
		return nil, err
	}
	parts := bytes.Split(bytes.TrimSpace(raw), []byte{0})
	if len(raw) == 0 {
		return map[string]gitSpecRevision{}, nil
	}
	if len(parts)%2 == 1 && len(bytes.TrimSpace(parts[len(parts)-1])) == 0 {
		parts = parts[:len(parts)-1]
	}
	if len(parts)%2 != 0 || len(parts) > 20000 {
		return nil, fmt.Errorf("invalid or excessive specification revision history")
	}
	type declared struct{ commit, id, tree string }
	var entries []declared
	for i := 0; i < len(parts); i += 2 {
		commit := strings.TrimSpace(string(parts[i]))
		id, tree, e := specRevisionTrailer(string(parts[i+1]))
		if e != nil {
			return nil, e
		}
		if id != "" {
			entries = append(entries, declared{commit, id, tree})
		}
	}
	if trees == nil {
		trees = map[string]string{}
	}
	var unresolved []string
	for _, entry := range entries {
		if _, ok := trees[entry.commit]; !ok {
			unresolved = append(unresolved, entry.commit)
		}
	}
	r.resolveSpecTrees(ctx, root, unresolved, trees)
	result := map[string]gitSpecRevision{}
	for _, entry := range entries {
		if actual, ok := trees[entry.commit]; !ok || actual != entry.tree {
			return nil, fmt.Errorf("specification revision %s changed its declared Git tree; assign a new revision ID", entry.id)
		}
		if previous, ok := result[entry.id]; ok && previous.Tree != entry.tree {
			return nil, fmt.Errorf("ambiguous specification revision %s", entry.id)
		}
		if _, ok := result[entry.id]; !ok {
			result[entry.id] = gitSpecRevision{Commit: entry.commit, Tree: entry.tree}
		}
	}
	return result, nil
}

// resolveSpecTrees records the specification tree of each commit in trees. It
// asks Git once for all of them; if that fails because some commit has no
// specification tree, it resolves them one at a time so only those commits are
// left unresolved, which the caller reports against the revision that declared
// them.
func (r authorityReader) resolveSpecTrees(ctx context.Context, root string, commits []string, trees map[string]string) {
	if len(commits) == 0 {
		return
	}
	batch := []string{"rev-parse"}
	for _, commit := range commits {
		batch = append(batch, commit+":"+SpecificationDirectory)
	}
	if out, err := r.text(ctx, root, batch...); err == nil {
		if lines := strings.Fields(out); len(lines) == len(commits) {
			for i, commit := range commits {
				trees[commit] = lines[i]
			}
			return
		}
	}
	for _, commit := range commits {
		if tree, err := r.text(ctx, root, "rev-parse", "--verify", commit+":"+SpecificationDirectory); err == nil {
			trees[commit] = tree
		}
	}
}

func specificationFiles(files map[string]canonicalFile) map[string]canonicalFile {
	selected := map[string]canonicalFile{}
	for name, file := range files {
		if name == SpecificationDirectory || strings.HasPrefix(name, SpecificationDirectory+"/") {
			selected[name] = file
		}
	}
	return selected
}

func declarationPath(name string) bool {
	return strings.HasSuffix(name, ".aplec.json") || strings.HasSuffix(name, ".aplec.yaml") || strings.HasSuffix(name, ".aplec.yml")
}

func decodeSpecDeclaration(raw []byte) (SpecDeclaration, error) {
	var d SpecDeclaration
	normalised, err := userdocument.JSON(raw)
	if err != nil {
		return d, err
	}
	decoder := json.NewDecoder(bytes.NewReader(normalised))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&d); err != nil {
		return d, err
	}
	if decoder.Decode(new(any)) != io.EOF {
		return d, fmt.Errorf("declaration contains trailing data")
	}
	return d, nil
}

func documentsFromSpecFiles(files map[string]canonicalFile, revision string) (map[string]SpecRevision, error) {
	declarations := map[string]SpecDeclaration{}
	names := make([]string, 0, len(files))
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		file := files[name]
		if name == SpecificationDirectory || file.Mode != "100644" {
			return nil, fmt.Errorf("specification paths must be regular files: %s", name)
		}
		if !declarationPath(name) {
			continue
		}
		d, err := decodeSpecDeclaration(file.Data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if _, exists := declarations[d.ID]; exists {
			return nil, fmt.Errorf("duplicate specification ID %q", d.ID)
		}
		declarations[d.ID] = d
	}
	result := map[string]SpecRevision{}
	for id, d := range declarations {
		doc := SpecRevision{ID: id, Title: d.Title, EntryPoint: d.EntryPoint, Requirements: d.Requirements, Files: map[string]string{}}
		for _, name := range append([]string{d.EntryPoint}, d.Constituents...) {
			if !strings.HasPrefix(name, SpecificationDirectory+"/") || !validSpecPath(name) {
				return nil, fmt.Errorf("specification constituent must stay inside specs/: %s", name)
			}
			if _, exists := doc.Files[name]; exists {
				return nil, fmt.Errorf("duplicate constituent %q", name)
			}
			file, exists := files[name]
			if !exists || file.Mode != "100644" {
				return nil, fmt.Errorf("missing or nonregular constituent %q", name)
			}
			doc.Files[name] = string(file.Data)
		}
		seen := map[string]bool{}
		for _, governor := range d.Governing {
			if _, exists := declarations[governor]; !exists || seen[governor] || governor == id {
				return nil, fmt.Errorf("unknown or repeated governing specification %q", governor)
			}
			seen[governor] = true
			doc.Governing = append(doc.Governing, SpecBinding{ID: governor, Baseline: revision})
		}
		if err := ValidateSpecRevision(doc); err != nil {
			return nil, err
		}
		result[id] = doc
	}
	visiting, resolved := map[string]bool{}, map[string]bool{}
	var govern func(string, int) error
	govern = func(id string, depth int) error {
		if visiting[id] || depth > 128 {
			return fmt.Errorf("cyclic or excessive governing specifications")
		}
		if resolved[id] {
			return nil
		}
		visiting[id] = true
		doc := result[id]
		doc.governingContent = map[string]string{}
		for _, binding := range doc.Governing {
			if err := govern(binding.ID, depth+1); err != nil {
				return err
			}
			doc.governingContent[binding.ID] = SpecDigest(result[binding.ID])
		}
		result[id] = doc
		visiting[id] = false
		resolved[id] = true
		return nil
	}
	for id := range result {
		if err := govern(id, 0); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func referencedSpecRevisions(s Snapshot) map[string]bool {
	ids := map[string]bool{}
	add := func(id string) {
		if id != "" {
			ids[id] = true
		}
	}
	for _, task := range s.Tasks {
		for _, binding := range task.Specifications {
			add(binding.Baseline)
		}
		for _, event := range task.History {
			for _, e := range event.Evidence {
				if e.Check != nil {
					add(e.Check.Baseline)
				}
			}
		}
	}
	for _, record := range s.EvidenceApplicability {
		add(record.SourceBaseline)
		add(record.TargetBaseline)
	}
	for _, plan := range s.Reconciliations {
		add(plan.Baseline)
	}
	return ids
}

func (r authorityReader) hydrateSpecifications(ctx context.Context, root, commit string, files map[string]canonicalFile, s *Snapshot) error {
	trees := map[string]string{}
	index, err := r.specRevisions(ctx, root, trees)
	if err != nil {
		return err
	}
	tree, treeErr := r.text(ctx, root, "rev-parse", "--verify", commit+":"+SpecificationDirectory)
	if treeErr != nil {
		tree = ""
	}
	current := "git:" + tree
	// Reusing a current identity must not depend on an unpublished side branch.
	// Historical lookup still considers all retained refs for rebase recovery.
	published, err := r.specRevisions(ctx, root, trees, commit)
	if err != nil {
		return err
	}
	keys := make([]string, 0, len(published))
	for id := range published {
		keys = append(keys, id)
	}
	sort.Strings(keys)
	for _, id := range keys {
		if published[id].Tree == tree {
			current = id
			break
		}
	}
	documents, err := documentsFromSpecFiles(specificationFiles(files), current)
	if err != nil {
		return err
	}
	s.Specifications = map[string]Specification{}
	for id, doc := range documents {
		s.Specifications[id] = Specification{ID: id, Current: current, Revisions: map[string]SpecRevision{current: doc}}
	}
	s.specificationTree, s.specificationRevision = tree, current
	for revision := range referencedSpecRevisions(*s) {
		if !validSpecRevisionID(revision) {
			return fmt.Errorf("specification reference needs a durable revision ID: %q", revision)
		}
		if revision == current {
			continue
		}
		where, exists := index[revision]
		if !exists {
			return fmt.Errorf("referenced specification revision %s is missing from Git history", revision)
		}
		historical, err := r.readTree(ctx, root, where.Commit, SpecificationDirectory)
		if err != nil {
			return err
		}
		resolved, err := documentsFromSpecFiles(historical, revision)
		if err != nil {
			return err
		}
		for id, doc := range resolved {
			spec, exists := s.Specifications[id]
			if !exists {
				spec = Specification{ID: id, Revisions: map[string]SpecRevision{}}
			}
			spec.Revisions[revision] = doc
			s.Specifications[id] = spec
		}
	}
	return nil
}

// ReadWorkingSpecifications validates authored files without publishing Git refs
// or modifying the real index. Its token fences a later explicit spec commit.
func ReadWorkingSpecifications(path string) (map[string]SpecRevision, string, error) {
	root, err := dedicatedRoot(context.Background(), path)
	if err != nil {
		return nil, "", err
	}
	files, err := readWorkingSpecFiles(root)
	if err != nil {
		return nil, "", err
	}
	documents, err := documentsFromSpecFiles(files, "working")
	return documents, specFilesToken(files), err
}

func specFilesToken(files map[string]canonicalFile) string {
	data, _ := json.Marshal(files)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func readWorkingSpecFiles(path string) (map[string]canonicalFile, error) {
	database, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer database.Close()
	info, err := database.Lstat(SpecificationDirectory)
	if os.IsNotExist(err) {
		return map[string]canonicalFile{}, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("specs/ must be an unlinked directory")
	}
	root, err := database.OpenRoot(SpecificationDirectory)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	files := map[string]canonicalFile{}
	var total int64
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("linked specification path %q", name)
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || info.Size() > maxCanonicalFileBytes || len(files) >= 10000 {
			return fmt.Errorf("nonregular or oversized specification path %q", name)
		}
		file, err := root.Open(name)
		if err != nil {
			return err
		}
		data, err := io.ReadAll(io.LimitReader(file, maxCanonicalFileBytes+1))
		closeErr := file.Close()
		if err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
		if len(data) > maxCanonicalFileBytes {
			return fmt.Errorf("specification file size bound exceeded")
		}
		total += int64(len(data))
		if total > maxCanonicalTreeBytes {
			return fmt.Errorf("specification tree size bound exceeded")
		}
		files[SpecificationDirectory+"/"+name] = canonicalFile{Mode: "100644", Data: data}
		return nil
	})
	return files, err
}

func assignSpecRevision(s *Snapshot, id string) {
	old := s.specificationRevision
	if validSpecRevisionID(old) {
		return
	}
	for key, spec := range s.Specifications {
		if spec.Current != old {
			continue
		}
		doc := spec.Revisions[old]
		for i := range doc.Governing {
			doc.Governing[i].Baseline = id
		}
		delete(spec.Revisions, old)
		spec.Revisions[id] = doc
		spec.Current = id
		s.Specifications[key] = spec
	}
	s.specificationRevision = id
}

// SpecGitDiff compares committed specification paths. The returned object IDs
// are immediate observations, never durable task or evidence identities.
func SpecGitDiff(path, from, to string) (string, error) {
	root, err := dedicatedRoot(context.Background(), path)
	if err != nil {
		return "", err
	}
	resolve := func(value string) (string, error) {
		return gitText(context.Background(), root, "rev-parse", "--verify", "--end-of-options", value+"^{commit}")
	}
	if to == "" {
		to = AuthorityRef
	}
	to, err = resolve(to)
	if err != nil {
		return "", err
	}
	if from == "" {
		from, err = (authorityReader{}).reconciliationTag(context.Background(), root)
		if err != nil {
			return "", err
		}
		if from == "" {
			from, err = gitText(context.Background(), root, "hash-object", "-t", "tree", "--stdin")
			if err != nil {
				return "", err
			}
		}
	} else {
		from, err = resolve(from)
		if err != nil {
			return "", err
		}
	}
	return gitText(context.Background(), root, "diff", "--no-ext-diff", "--no-textconv", from, to, "--", SpecificationDirectory)
}

func replaceSpecFiles(files, authored map[string]canonicalFile) map[string]canonicalFile {
	result := make(map[string]canonicalFile, len(files)+len(authored))
	for name, file := range files {
		if !strings.HasPrefix(name, SpecificationDirectory+"/") {
			result[name] = file
		}
	}
	for name, file := range authored {
		result[name] = file
	}
	return result
}

func mergeSpecViews(current, historical map[string]Specification) map[string]Specification {
	for id, old := range historical {
		spec, exists := current[id]
		if !exists {
			spec = Specification{ID: id, Revisions: map[string]SpecRevision{}}
		}
		for ref, doc := range old.Revisions {
			if _, exists := spec.Revisions[ref]; !exists {
				spec.Revisions[ref] = doc
			}
		}
		current[id] = spec
	}
	return current
}

func specBindingCurrent(s Snapshot, b SpecBinding) bool {
	spec, ok := s.Specifications[b.ID]
	if !ok || spec.Current == "" {
		return false
	}
	old, ok := spec.Revisions[b.Baseline]
	if !ok {
		return false
	}
	if b.Baseline == spec.Current {
		return true
	}
	return SpecDigest(old) == SpecDigest(spec.Revisions[spec.Current])
}

func prepareDurableSpecReference(s *Snapshot, r *Request, reserved *string) (string, error) {
	needs := false
	if r.Action == "assessment.record" || r.Action == "assessment.plan" || r.Action == "assessment.materialize" {
		needs = true
	}
	if r.Action == "spec.reconcile" {
		if r.ExpectedReconciled == nil || *r.ExpectedReconciled != s.ReconciledCommit {
			return "", fmt.Errorf("reconciliation requires the original observed tag value")
		}
		items, err := ProposedSpecReconciliation(*s, r.SpecID, r.Reconciliation, r.Project)
		if err != nil {
			return "", err
		}
		needs = len(items) > 0
	}
	if r.Action == "spec.reassess" {
		needs = r.Reassessment != nil && len(r.Reassessment.Selections) > 0
	}
	if !needs || validSpecRevisionID(s.specificationRevision) {
		return "", nil
	}
	if *reserved == "" {
		*reserved = newID()
	}
	old := s.specificationRevision
	assignSpecRevision(s, *reserved)
	if r.Reassessment != nil {
		copy := *r.Reassessment
		copy.Selections = append([]ReassessmentSelection(nil), copy.Selections...)
		for i := range copy.Selections {
			if copy.Selections[i].TargetBaseline == old {
				copy.Selections[i].TargetBaseline = *reserved
			}
		}
		r.Reassessment = &copy
	}
	return *reserved, nil
}

func specChangesAccounted(s Snapshot) bool {
	for id, spec := range s.Specifications {
		if spec.Current == "" {
			continue
		}
		work, err := ProposedSpecWork(s, id)
		if err != nil || len(work) > 0 {
			return false
		}
	}
	for _, task := range s.Tasks {
		if TaskOutcome(s, task) != "" {
			continue
		}
		if SpecificationProblem(s, task) != "" {
			return false
		}
	}
	return true
}
