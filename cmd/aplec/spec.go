package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/assessment"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

func requestFromOptions(o options) (core.Request, error) {
	r := core.Request{OperationID: o.get("operation-id"), Reason: o.get("reason"), ExpectedCommit: o.get("expected-commit")}
	if r.OperationID == "" {
		r.OperationID = newID()
	}
	if v := o.get("expected-revision"); v != "" {
		n, e := strconv.ParseInt(v, 10, 64)
		if e != nil {
			return r, e
		}
		r.ExpectedRevision = &n
	}
	return r, nil
}

func specCommand(words []string, o options, in io.Reader, out io.Writer) error {
	if len(words) == 0 {
		return fmt.Errorf("use spec SELECTOR inspect|diff|reconcile|coverage|impact, spec list or spec validate; '*' explicitly selects all")
	}
	operation := words[0]
	if len(words) > 1 {
		operation = words[1]
	}
	allowed := " store format "
	switch operation {
	case "diff":
		allowed += " config operation-id reason expected-commit expected-revision "
	case "reconcile":
		allowed += " update plan dry-run operation-id reason expected-commit expected-revision "
	case "finding":
		allowed += " assessment config file reason operation-id expected-commit expected-revision "
	}
	for key := range o {
		if !strings.Contains(allowed, " "+key+" ") {
			return fmt.Errorf("option --%s is not supported by spec %s", key, operation)
		}
	}
	root, err := storepaths.One(o["store"])
	if err != nil {
		return err
	}
	if words[0] == "validate" {
		if len(words) != 1 {
			return fmt.Errorf("spec validate takes no selector")
		}
		docs, token, e := core.ReadWorkingSpecifications(root)
		if e != nil {
			return e
		}
		return encode(out, map[string]any{"valid": true, "specifications": len(docs), "working_content_token": token})
	}
	s, err := core.ReadSnapshot(root)
	if err != nil {
		return err
	}
	candidates := []string{}
	for id := range s.Specifications {
		candidates = append(candidates, id)
	}
	sort.Strings(candidates)
	if words[0] == "list" {
		if len(words) != 1 {
			return fmt.Errorf("spec list takes no selector")
		}
		return encode(out, candidates)
	}
	if len(words) < 2 {
		return fmt.Errorf("spec requires an explicit selector and operation")
	}
	selector, action := words[0], words[1]
	var ids []string
	if selector != "-" {
		ids, err = core.SelectIDs(selector, candidates)
		if err != nil {
			return err
		}
	} else if action != "reconcile" {
		return fmt.Errorf("stdin selector '-' requires reconcile")
	}
	if !strings.Contains(" inspect diff reconcile coverage impact finding ", " "+action+" ") {
		return fmt.Errorf("unknown spec operation %q", action)
	}
	if format := o.get("format"); format != "" {
		allowed := []string{"json"}
		if action == "diff" {
			allowed = append(allowed, "jsonl")
		}
		if action == "reconcile" {
			allowed = append(allowed, "text", "ids")
		}
		valid := false
		for _, item := range allowed {
			valid = valid || format == item
		}
		if !valid {
			return fmt.Errorf("unsupported format %q for spec %s", format, action)
		}
	}
	if action == "finding" {
		return findingCommand(root, s, ids, words[2:], o, in, out)
	}
	if len(words) != 2 {
		return fmt.Errorf("too many specification arguments")
	}
	if action == "inspect" {
		for _, id := range ids {
			spec := s.Specifications[id]
			if err = encode(out, spec.Revisions[spec.Current]); err != nil {
				return err
			}
		}
		return nil
	}
	if action == "diff" {
		if format := o.get("format"); format != "" && format != "json" && format != "jsonl" {
			return fmt.Errorf("spec diff format must be json or jsonl")
		}
		if o.get("config") == "" {
			return fmt.Errorf("spec diff requires --config ABSOLUTE_ASSESSMENT_YAML")
		}
		c, e := assessment.LoadForStore(o.get("config"), root, s)
		if e != nil {
			return e
		}
		if _, e = core.CurrentAssessmentSpecTree(root); e != nil {
			return e
		}
		for component, path := range c.Repositories {
			if _, e = core.CaptureProduct(context.Background(), component, path, ""); e != nil {
				return e
			}
		}
		st, e := core.Open(root)
		if e != nil {
			return e
		}
		defer st.Close()
		records := []core.AssessmentRecord{}
		for _, id := range ids {
			req, e := requestFromOptions(o)
			if e != nil {
				return e
			}
			req.OperationID += "/" + id
			c.RecordID = fmt.Sprintf("assessment-%x", sha256.Sum256([]byte(req.OperationID)))
			if prior, ok := s.Assessments[c.RecordID]; ok {
				if prior.AssessorConfigDigest != assessment.ConfigIdentity(c) {
					return fmt.Errorf("operation ID already used with a different assessor configuration")
				}
				records = append(records, prior)
				if o.get("format") == "jsonl" {
					if e = json.NewEncoder(out).Encode(prior); e != nil {
						return e
					}
				}
				continue
			}
			a, e := assessment.Run(context.Background(), root, c, s, id, nil, "")
			if e != nil {
				return e
			}
			req.Action = "assessment.record"
			req.Assessment = &a
			if _, e = st.Apply(req); e != nil {
				return e
			}
			records = append(records, a)
			if o.get("format") == "jsonl" {
				if e = json.NewEncoder(out).Encode(a); e != nil {
					return e
				}
			}
		}
		if o.get("format") != "jsonl" {
			return encode(out, records)
		}
		return nil
	}
	if action == "coverage" || action == "impact" {
		items := []map[string]any{}
		dispositions := map[string][]core.FindingDisposition{}
		for _, d := range s.FindingDispositions {
			dispositions[d.AssessmentID] = append(dispositions[d.AssessmentID], d)
		}
		for id, values := range dispositions {
			sort.Slice(values, func(i, j int) bool {
				if values[i].At == values[j].At {
					return values[i].ID < values[j].ID
				}
				return values[i].At < values[j].At
			})
			dispositions[id] = values
		}
		superseded := map[string][]string{}
		for _, a := range s.Assessments {
			if a.Supersedes != "" {
				superseded[a.Supersedes] = append(superseded[a.Supersedes], a.ID)
			}
		}
		for _, values := range superseded {
			sort.Strings(values)
		}
		for _, id := range ids {
			records := retainedAssessments(s, id)
			views := []map[string]any{}
			current := s.Specifications[id]
			currentDigest := core.SpecDigest(current.Revisions[current.Current])
			for _, a := range records {
				var fresh any
				freshness := "not_revalidated"
				problem := "Current product and external artifact bytes are not revalidated by this retained view; reconciliation validates exact inputs before creating tasks."
				if a.SpecDigest != currentDigest {
					fresh = false
					freshness = "stale"
					problem = "Specification or governing requirements changed."
				} else if len(superseded[a.ID]) > 0 {
					fresh = false
					freshness = "superseded"
					problem = "A retained correction supersedes this assessment."
				}
				d := dispositions[a.ID]
				if d == nil {
					d = []core.FindingDisposition{}
				}
				replacements := superseded[a.ID]
				if replacements == nil {
					replacements = []string{}
				}
				views = append(views, map[string]any{"assessment": a, "fresh": fresh, "freshness": freshness, "freshness_problem": problem, "dispositions": d, "superseded_by": replacements})
			}
			item := map[string]any{"spec_id": id, "assessments": views, "semantics": "retained evidence view; no fresh assessment or absence-of-unknown-dependencies claim"}
			if action == "impact" {
				tasks := []core.Task{}
				for _, t := range s.Tasks {
					bound := false
					for _, b := range t.Specifications {
						bound = bound || b.ID == id
					}
					for _, tag := range t.Tags {
						bound = bound || tag == "spec:"+id
					}
					if bound {
						tasks = append(tasks, t)
					}
				}
				sort.Slice(tasks, func(i, j int) bool { return tasks[i].ID < tasks[j].ID })
				item["known_tasks"] = tasks
			}
			items = append(items, item)
		}
		return encode(out, items)
	}
	return reconcileCommand(root, s, ids, selector == "-", o, in, out)
}

func retainedAssessments(s core.Snapshot, id string) []core.AssessmentRecord {
	values := []core.AssessmentRecord{}
	for _, a := range s.Assessments {
		if a.SpecID == id {
			values = append(values, a)
		}
	}
	sort.Slice(values, func(i, j int) bool {
		if values[i].CompletedAt == values[j].CompletedAt {
			return values[i].ID < values[j].ID
		}
		return values[i].CompletedAt < values[j].CompletedAt
	})
	return values
}

func reconcileCommand(root string, s core.Snapshot, ids []string, stdin bool, o options, in io.Reader, out io.Writer) error {
	req, err := requestFromOptions(o)
	if err != nil {
		return err
	}
	st, err := core.Open(root)
	if err != nil {
		return err
	}
	defer st.Close()
	if planID := o.get("plan"); planID != "" {
		if stdin || o.get("dry-run") == "true" || o.get("update") != "" {
			return fmt.Errorf("--plan applies exactly a saved plan; omit stdin, --dry-run and --update")
		}
		p, ok := s.RemediationPlans[planID]
		if !ok {
			return fmt.Errorf("unknown saved plan %s", planID)
		}
		selected := map[string]bool{}
		for _, id := range ids {
			selected[id] = true
		}
		for _, aid := range p.Assessments {
			if !selected[s.Assessments[aid].SpecID] {
				return fmt.Errorf("saved plan contains a specification outside the explicit selector")
			}
		}
		req.Action = "assessment.materialize"
		req.PlanID = planID
		result, e := st.Apply(req)
		if e != nil {
			return e
		}
		return outputPlanTasks(out, *result.RemediationPlan, o)
	}
	selected := []string{}
	if stdin {
		received := []core.AssessmentRecord{}
		total := 0
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 4096), 8<<20)
		for scanner.Scan() {
			total += len(scanner.Bytes())
			if total > 64<<20 {
				return fmt.Errorf("stdin assessments exceed 64 MiB; split the JSONL stream")
			}
			if len(bytes.TrimSpace(scanner.Bytes())) == 0 {
				continue
			}
			var a core.AssessmentRecord
			dec := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
			dec.DisallowUnknownFields()
			if err = dec.Decode(&a); err != nil {
				return fmt.Errorf("stdin requires one retained assessment JSON object per line: %w", err)
			}
			if dec.Decode(new(any)) != io.EOF {
				return fmt.Errorf("stdin requires exactly one assessment JSON object per line")
			}
			received = append(received, a)
		}
		if err = scanner.Err(); err != nil {
			return err
		}
		if len(received) == 0 {
			return fmt.Errorf("empty stdin selects no assessments")
		}
		// A shell starts both pipeline commands together. Upstream assessments
		// are committed while this reader waits, after our initial observation.
		s, err = core.ReadSnapshot(root)
		if err != nil {
			return err
		}
		for _, a := range received {
			stored, ok := s.Assessments[a.ID]
			if !ok || !jsonEqual(stored, a) {
				return fmt.Errorf("stdin assessment %s does not match the retained immutable record", a.ID)
			}
			selected = append(selected, a.ID)
		}
	} else {
		for _, id := range ids {
			records := retainedAssessments(s, id)
			if len(records) == 0 {
				return fmt.Errorf("no retained assessment for %s; run spec %s diff", id, id)
			}
			selected = append(selected, records[len(records)-1].ID)
		}
	}
	for _, id := range selected {
		if err = core.AssessmentFreshness(root, s, s.Assessments[id]); err != nil {
			return err
		}
	}
	p, err := core.NewRemediationPlan(s, selected, o.get("update"))
	if err != nil {
		return err
	}
	// Durable operation identity also fixes preview identity across CLI retries.
	p.ID = "plan-" + req.OperationID
	if prior, ok := s.RemediationPlans[p.ID]; ok {
		if prior.Direction != p.Direction || !jsonEqual(prior.Assessments, p.Assessments) || prior.DispositionDigest != p.DispositionDigest {
			return fmt.Errorf("operation ID already retained a different reconciliation plan")
		}
		p = prior
		if o.get("dry-run") == "true" {
			return encode(out, p)
		}
		req.OperationID += "/materialize"
		req.Action = "assessment.materialize"
		req.PlanID = p.ID
		result, e := st.Apply(req)
		if e != nil {
			return e
		}
		return outputPlanTasks(out, *result.RemediationPlan, o)
	}
	req.Action = "assessment.plan"
	req.RemediationPlan = &p
	result, err := st.Apply(req)
	if err != nil {
		return err
	}
	p = *result.RemediationPlan
	if o.get("dry-run") == "true" {
		return encode(out, p)
	}
	req.OperationID += "/materialize"
	req.Action = "assessment.materialize"
	req.RemediationPlan = nil
	req.PlanID = p.ID
	req.ExpectedCommit = ""
	req.ExpectedRevision = nil
	result, err = st.Apply(req)
	if err != nil {
		return err
	}
	return outputPlanTasks(out, *result.RemediationPlan, o)
}
func jsonEqual(a, b any) bool {
	aa, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return bytes.Equal(aa, bb)
}
func outputPlanTasks(out io.Writer, p core.RemediationPlan, o options) error {
	if o.get("format") == "json" {
		return encode(out, p)
	}
	for _, t := range p.Tasks {
		if _, err := fmt.Fprintln(out, t.ID); err != nil {
			return err
		}
	}
	return nil
}

func findingCommand(root string, s core.Snapshot, ids, words []string, o options, in io.Reader, out io.Writer) error {
	if len(ids) != 1 || len(words) != 2 || words[0] == "" || (words[1] != "challenge" && words[1] != "dismiss") {
		return fmt.Errorf("use spec EXACT_ID finding FINDING challenge|dismiss --reason REASON [--file EVIDENCE]")
	}
	if strings.TrimSpace(o.get("reason")) == "" {
		return fmt.Errorf("finding decision requires --reason")
	}
	req, err := requestFromOptions(o)
	if err != nil {
		return err
	}
	dispositionID := "finding-" + req.OperationID
	priorDisposition, retrying := s.FindingDispositions[dispositionID]
	var a core.AssessmentRecord
	aid := o.get("assessment")
	if retrying {
		if aid != "" && aid != priorDisposition.AssessmentID {
			return fmt.Errorf("operation ID already used for a different finding decision")
		}
		aid = priorDisposition.AssessmentID
	}
	if aid != "" {
		a = s.Assessments[aid]
		if a.SpecID != ids[0] {
			return fmt.Errorf("assessment does not belong to selected specification")
		}
	} else {
		records := retainedAssessments(s, ids[0])
		if len(records) == 0 {
			return fmt.Errorf("no retained assessment")
		}
		a = records[len(records)-1]
	}
	found := false
	for _, f := range a.Findings {
		found = found || f.ID == words[0]
	}
	if !found {
		return fmt.Errorf("finding not present in the selected assessment")
	}
	evidence := ""
	if path := o.get("file"); path != "" {
		var reader io.Reader = in
		if path != "-" {
			file, err := os.Open(path)
			if err != nil {
				return err
			}
			defer file.Close()
			reader = file
		}
		raw, err := io.ReadAll(io.LimitReader(reader, (1<<20)+1))
		if err != nil {
			return err
		}
		if len(raw) > 1<<20 {
			return fmt.Errorf("challenge evidence exceeds 1 MiB")
		}
		evidence = string(raw)
	}
	if retrying {
		kind := "dismissed"
		if words[1] == "challenge" {
			kind = "challenged"
		}
		if priorDisposition.Kind != kind || priorDisposition.FindingID != words[0] || priorDisposition.Reason != o.get("reason") || priorDisposition.Evidence != evidence {
			return fmt.Errorf("operation ID already used for a different finding decision")
		}
		if kind == "dismissed" {
			return encode(out, priorDisposition)
		}
		recordID := fmt.Sprintf("challenge-%x", sha256.Sum256([]byte(req.OperationID)))
		if correction, ok := s.Assessments[recordID]; ok {
			return encode(out, correction)
		}
	}
	if err := core.AssessmentFreshness(root, s, a); err != nil {
		return err
	}
	var config assessment.Config
	if words[1] == "challenge" {
		if o.get("config") == "" {
			return fmt.Errorf("challenge requires --config ASSESSMENT_YAML")
		}
		config, err = assessment.LoadForStore(o.get("config"), root, s)
		if err != nil {
			return err
		}
	}
	d := core.FindingDisposition{ID: dispositionID, AssessmentID: a.ID, FindingID: words[0], Kind: "dismissed", Reason: o.get("reason"), Evidence: evidence, At: time.Now().UTC().Format(time.RFC3339Nano)}
	if words[1] == "challenge" {
		d.Kind = "challenged"
	}
	if retrying {
		d = priorDisposition
	}
	req.Action = "assessment.disposition"
	req.Disposition = &d
	st, err := core.Open(root)
	if err != nil {
		return err
	}
	defer st.Close()
	result, err := st.Apply(req)
	if err != nil {
		return err
	}
	if words[1] == "dismiss" {
		return encode(out, result.Disposition)
	}
	config.RecordID = fmt.Sprintf("challenge-%x", sha256.Sum256([]byte(req.OperationID)))
	next, err := assessment.Run(context.Background(), root, config, s, ids[0], &a, "Finding "+words[0]+": "+d.Reason+"\n"+evidence)
	if err != nil {
		return err
	}
	req.OperationID += "/revision"
	req.Action = "assessment.record"
	req.Disposition = nil
	req.Assessment = &next
	req.ExpectedCommit = ""
	req.ExpectedRevision = nil
	if _, err = st.Apply(req); err != nil {
		return err
	}
	return encode(out, next)
}
