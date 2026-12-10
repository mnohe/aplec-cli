package planner

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/configfile"
	"github.com/mnohe/aplec/internal/core"
	"github.com/mnohe/aplec/internal/storepaths"
)

const usage = `Usage: aplec report forecast [--store PATH] --as-of TIME [options]

Read committed state and forecast the complete selected graph.
Use --tag TAG and --store PATH repeatedly to select tag groups and stores.
Without --store, use saved daemon registrations, then ./aplec-db if none exist.
Use --start, --end, or --week to restrict the report after scheduling.
Use --output DIR to regenerate JSON, board and Gantt artifacts.

`

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(value string) error {
	if strings.TrimSpace(value) != value || value == "" {
		return fmt.Errorf("requires a nonblank value")
	}
	*s = append(*s, value)
	return nil
}

type config struct {
	Schema                      int                   `json:"schema,omitempty"`
	Workers                     map[string]int        `json:"workers,omitempty"`
	Tags                        []string              `json:"tags,omitempty"`
	Resources                   []Resource            `json:"resources,omitempty"`
	Milestones                  []MilestoneDefinition `json:"milestones,omitempty"`
	VerificationMode            string                `json:"verification_mode,omitempty"`
	DefaultVerificationEstimate *core.PlanEstimate    `json:"default_verification_estimate,omitempty"`
	TaskBaseURL                 string                `json:"task_base_url,omitempty"`
}

func checkVerificationMode(mode string) error {
	if mode != "" && mode != "policy" && mode != "implementation-only" {
		return fmt.Errorf("invalid verification_mode %q", mode)
	}
	return nil
}

func readJSON(r io.Reader, target any, strict bool) error {
	d := json.NewDecoder(r)
	if strict {
		d.DisallowUnknownFields()
	}
	if err := d.Decode(target); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON object")
	}
	return nil
}

func readConfigFile(path string, target any, strict bool) error {
	raw, err := configfile.Read(path)
	if err != nil {
		return err
	}
	if err := configfile.Decode(raw, target, strict); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

func loadConfig(path string) (config, error) {
	var c config
	if path == "" {
		path = os.Getenv("APLEC_REPORT_CONFIG")
		if path != "" && !filepath.IsAbs(path) {
			return c, fmt.Errorf("APLEC_REPORT_CONFIG must contain an absolute path")
		}
	}
	if path != "" {
		if err := readConfigFile(path, &c, true); err != nil {
			return c, err
		}
	}
	if c.Workers == nil {
		c.Workers = map[string]int{}
	}
	if c.Schema != 0 && c.Schema != 1 {
		return c, fmt.Errorf("unsupported plan configuration schema %d", c.Schema)
	}
	return c, checkVerificationMode(c.VerificationMode)
}

func (c config) options(asOf time.Time) Options {
	return Options{
		AsOf: asOf, Tags: c.Tags, Workers: c.Workers, Resources: c.Resources, Milestones: c.Milestones,
		ImplementationOnly: c.VerificationMode == "implementation-only", DefaultVerificationEstimate: c.DefaultVerificationEstimate,
	}
}

// Run implements the read-only CLI and the daemon's JSON forecast protocol.
func Run(args []string, in io.Reader, out, stderr io.Writer) error {
	f := flag.NewFlagSet("report forecast", flag.ContinueOnError)
	f.SetOutput(stderr)
	f.Usage = func() {
		fmt.Fprint(f.Output(), usage)
		f.PrintDefaults()
	}
	var stores, projects stringList
	f.Var(&stores, "store", "dedicated Aplec datastore path (repeatable)")
	f.Var(&projects, "tag", "task tag (repeatable)")
	asOf := f.String("as-of", "", "observation anchor in RFC 3339")
	start := f.String("start", "", "report start date or RFC 3339 timestamp")
	end := f.String("end", "", "exclusive report end date or RFC 3339 timestamp")
	week := f.Bool("week", false, "start the report one week before as-of")
	output := f.String("output", "", "report output directory")
	settings := f.String("config", "", "planning configuration YAML")
	registry := f.String("resources", "", "resource capacity registry YAML")
	reportSettings := f.String("report-settings", "", "tag groups and reportMilestones YAML")
	baseline := f.String("baseline", "", "pinned comparison baseline JSON")

	workers := f.Int("workers", 0, "implementation pool capacity")
	verifiers := f.Int("verifiers", 0, "verification pool capacity")
	mode := f.String("verification-mode", "", "policy or implementation-only")
	skipInvalid := f.Bool("skip-invalid", false, "include undated tasks and diagnostics without failing the command")
	taskURL := f.String("task-base-url", "", "task hyperlink prefix ending in /")
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if len(args) == 0 {
		f.SetOutput(out)
		f.Usage()
		return nil
	}
	if f.NArg() != 0 {
		return fmt.Errorf("report forecast accepts only options")
	}
	paths, err := storepaths.Resolve(stores)
	if err != nil {
		return err
	}
	stores = paths
	anchor, err := time.Parse(time.RFC3339Nano, *asOf)
	if err != nil {
		return fmt.Errorf("report forecast requires --as-of with an RFC 3339 timestamp: %w", err)
	}
	window, err := reportWindow(anchor, *start, *end, *week)
	if err != nil {
		return err
	}
	c, err := loadConfig(*settings)
	if err != nil {
		return err
	}
	f.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "workers":
			c.Workers[implementer] = *workers
		case "verifiers":
			c.Workers[verifier] = *verifiers
		case "verification-mode":
			c.VerificationMode = *mode
		}
	})
	if err := checkVerificationMode(c.VerificationMode); err != nil {
		return err
	}
	if *registry != "" {
		var file struct {
			Resources []Resource `json:"resources"`
		}
		// Compatible source registries can contain probe declarations. This
		// reader extracts capacity and identity fields without interpreting probes.
		if err := readConfigFile(*registry, &file, false); err != nil {
			return err
		}
		if file.Resources == nil {
			return fmt.Errorf("resource registry requires a resources array")
		}
		c.Resources = file.Resources
	}
	if *reportSettings != "" {
		var file struct {
			Tags       []string              `json:"tags"`
			Milestones []MilestoneDefinition `json:"reportMilestones"`
		}
		if err := readConfigFile(*reportSettings, &file, true); err != nil {
			return err
		}
		c.Tags, c.Milestones = file.Tags, file.Milestones
	}
	if len(projects) > 0 {
		c.Tags = projects
	}
	if *taskURL != "" {
		c.TaskBaseURL = *taskURL
	}
	if err := validateTaskURL(c.TaskBaseURL); err != nil {
		return err
	}
	options := c.options(anchor)
	baselinePath := *baseline
	if baselinePath != "" {
		options.Baseline = new(Baseline)
		if err := readConfigFile(baselinePath, options.Baseline, false); err != nil {
			return err
		}
		if options.Baseline.Tasks == nil {
			return fmt.Errorf("baseline requires a tasks array")
		}
	}
	if *output != "" {
		if err := safeOutput(*output, stores); err != nil {
			return err
		}
	}
	var snapshots []core.Snapshot
	for _, path := range stores {
		snapshot, err := core.ReadSnapshot(path)
		if err != nil {
			return fmt.Errorf("observe store %s: %w", path, err)
		}
		snapshots = append(snapshots, snapshot)
	}
	schedule, err := Build(snapshots, options)
	if err != nil {
		return err
	}
	report := window.Apply(schedule)
	if err := writeJSON(out, report); err != nil {
		return err
	}
	if !*skipInvalid {
		for _, d := range schedule.Diagnostics {
			if d.Severity == "error" {
				return fmt.Errorf("plan contains unschedulable work; review JSON diagnostics or pass --skip-invalid")
			}
		}
	}
	if *output != "" {
		return writeArtifacts(*output, schedule, report, c.TaskBaseURL)
	}
	return nil
}

func writeJSON(w io.Writer, value any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(value)
}

func validateTaskURL(base string) error {
	if base == "" {
		return nil
	}
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || !strings.HasSuffix(base, "/") {
		return fmt.Errorf("task URL prefix must be an absolute HTTP(S) URL ending in /")
	}
	return nil
}

type forecastProduct struct {
	QueueFocus *core.QueueFocus     `json:"queue_focus,omitempty"`
	Product    string               `json:"product"`
	Revision   int64                `json:"revision"`
	Commit     string               `json:"commit,omitempty"`
	Tasks      map[string]core.Task `json:"tasks"`
}

func runForecast(args []string, in io.Reader, out io.Writer) error {
	if len(args) != 2 || args[0] != "--protocol" || args[1] != "1" {
		return fmt.Errorf("forecast requires --protocol 1")
	}
	var request struct {
		Version  int               `json:"version"`
		AsOf     time.Time         `json:"as_of"`
		Products []forecastProduct `json:"products"`
	}
	if err := readJSON(in, &request, true); err != nil {
		return err
	}
	if request.Version != 1 || request.Products == nil {
		return fmt.Errorf("forecast requires version 1 and a products array")
	}
	c, err := loadConfig("")
	if err != nil {
		return err
	}
	var snapshots []core.Snapshot
	for _, product := range request.Products {
		snapshots = append(snapshots, core.Snapshot{ProductID: product.Product, AuthorityCommit: product.Commit, Revision: product.Revision, Tasks: product.Tasks, QueueFocus: product.QueueFocus})
	}
	options := c.options(request.AsOf)
	options.withoutReceiptProof = true
	options.Milestones = nil
	options.Tags = nil
	schedule, err := Build(snapshots, options)
	if err != nil {
		return err
	}
	type scheduled struct {
		Product string    `json:"product"`
		Task    string    `json:"task"`
		Finish  time.Time `json:"finish"`
	}
	rows := []scheduled{}
	for _, row := range schedule.Tasks {
		if row.FinishForecast {
			rows = append(rows, scheduled{row.Product, row.ID, *row.End})
		}
	}
	return writeJSON(out, struct {
		Version   int         `json:"version"`
		Scheduled []scheduled `json:"scheduled"`
	}{1, rows})
}
