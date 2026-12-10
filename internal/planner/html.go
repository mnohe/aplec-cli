package planner

import (
	"encoding/base64"
	"fmt"
	"html/template"
	"io"
	"net/url"
	"strings"
	"time"
)

type link struct {
	Label, URL string
}

type bar struct {
	Kind, Label string
	Style       template.CSS
}

type card struct {
	Row
	Anchor, URL, Label string
	Links              []link
	Bars               []bar
}

type lane struct {
	Name  string
	Cards []card
}

type page struct {
	Report
	Gantt          bool
	Title          string
	Axis           []string
	Lanes          []lane
	Cards          []card
	MilestoneLinks map[string]*link
}

func cardAnchor(key taskKey) string {
	return "task-" + base64.RawURLEncoding.EncodeToString([]byte(key.product+"\x00"+key.id))
}

func writeHTML(w io.Writer, report Report, baseURL string, gantt bool) error {
	p := page{Report: report, Gantt: gantt, Title: "Planning board", MilestoneLinks: map[string]*link{}}
	visible := map[taskKey]bool{}
	for _, row := range report.Tasks {
		visible[taskKey{row.Product, row.ID}] = true
	}
	for _, m := range report.Milestones {
		key := taskKey{m.Product, m.Task}
		if visible[key] {
			path := ""
			if gantt {
				path = "board.html"
			}
			p.MilestoneLinks[m.ID] = &link{m.Task, path + "#" + cardAnchor(key)}
		}
	}
	first, last := chartBounds(report)
	if gantt {
		p.Title = "Schedule"
		if !first.IsZero() {
			for i := 0; i <= 4; i++ {
				seconds := first.Unix() + (last.Unix()-first.Unix())*int64(i)/4
				p.Axis = append(p.Axis, time.Unix(seconds, 0).UTC().Format("Jan 02 15:04"))
			}
		}
	}
	byLane := map[string][]card{}
	var other []card
	known := map[string]bool{"planning": true, "ready": true, "ongoing": true, "waiting": true, "done": true, "cancelled": true}
	for _, row := range report.Tasks {
		key := taskKey{row.Product, row.ID}
		c := card{Row: row, Anchor: cardAnchor(key), Label: row.ID}
		if baseURL != "" {
			c.URL = baseURL + url.PathEscape(row.ID)
		}
		if len(report.Sources) > 1 {
			c.Label = row.Product + " / " + row.ID
		}
		addLink := func(dep, label string) {
			key := taskKey{row.Product, dep}
			display := link{Label: dep + label}
			if visible[key] {
				display.URL = "#" + cardAnchor(key)
			}
			c.Links = append(c.Links, display)
		}
		for _, dep := range row.Dependencies {
			var label string
			switch row.DependencyMilestones[dep] {
			case "implementation_finished":
				label = " (implementation finished)"
			case "submitted":
				label = " (submitted)"
			}
			addLink(dep, label)
		}
		for _, dep := range row.VerificationDependencies {
			addLink(dep, " (pass required for verification)")
		}
		if gantt {
			if row.Start != nil && row.End != nil {
				c.Bars = chartBars(c.Row, first, last)
				p.Cards = append(p.Cards, c)
			}
		} else if known[row.State] {
			byLane[row.State] = append(byLane[row.State], c)
		} else {
			other = append(other, c)
		}
	}
	for _, state := range []string{"planning", "ready", "ongoing", "waiting", "done", "cancelled"} {
		if cards := byLane[state]; len(cards) > 0 {
			p.Lanes = append(p.Lanes, lane{state, cards})
		}
	}
	if len(other) > 0 {
		p.Lanes = append(p.Lanes, lane{"other observed states", other})
	}
	return reportTemplate.Execute(w, p)
}

func chartBounds(report Report) (time.Time, time.Time) {
	first, last := time.Time{}, time.Time{}
	for _, row := range report.Tasks {
		if row.Start == nil || row.End == nil {
			continue
		}
		if first.IsZero() || row.Start.Before(first) {
			first = *row.Start
		}
		last = latest(last, *row.End)
		if row.Baseline != nil {
			if t, err := dated(row.Baseline.PlannedStart); err == nil && t.Before(first) {
				first = t
			}
			if t, err := dated(row.Baseline.PlannedEnd); err == nil {
				last = latest(last, t)
			}
		}
	}
	if report.Window.Start != nil && first.Before(*report.Window.Start) && !first.IsZero() {
		first = *report.Window.Start
	}
	if report.Window.End != nil && last.After(*report.Window.End) {
		last = *report.Window.End
	}
	if !first.IsZero() && last.Unix()-first.Unix() < 60 {
		last = first.Add(time.Minute)
	}
	return first, last
}

func chartBars(row Row, first, last time.Time) []bar {
	var bars []bar
	seconds := float64(last.Unix() - first.Unix())
	position := func(t time.Time) float64 {
		return min(100, max(0, 100*float64(t.Unix()-first.Unix())/seconds))
	}
	add := func(kind, label string, start, end time.Time) {
		if end.Before(first) || start.After(last) {
			return
		}
		left, right := position(start), position(end)
		bars = append(bars, bar{Kind: kind, Label: label,
			Style: template.CSS(fmt.Sprintf("left:%.4f%%;width:%.4f%%", left, right-left))})
	}
	if b := row.Baseline; b != nil {
		start, startErr := dated(b.PlannedStart)
		end, endErr := dated(b.PlannedEnd)
		if startErr == nil && endErr == nil {
			add("baseline", "Baseline "+b.PlannedStart+" to "+b.PlannedEnd, start, end)
		}
	}
	if row.Kind == "actual" {
		add("actual", "Observed interval", *row.Start, *row.End)
	}
	for _, phase := range row.Phases {
		add(phase.Role, phase.Role+" "+formatDate(&phase.Start)+" to "+formatDate(&phase.End), phase.Start, phase.End)
	}
	return bars
}

var reportTemplate = template.Must(template.New("plan").Funcs(template.FuncMap{
	"stamp": formatDate,
	"join":  strings.Join,
}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>{{.Title}} · Aplec</title>
<style>
:root{font:15px/1.5 system-ui,sans-serif;color:#142532;background:#f3f6f7}
body{margin:0 auto;max-width:92rem;padding:2rem clamp(1rem,4vw,4rem)}
a{color:#1454a0;text-underline-offset:.18em}h1{font-size:2.1rem;margin:.5rem 0}h2{font-size:1.15rem;margin:1.5rem 0 .6rem}h3{margin:0;font-size:1rem}
nav{display:flex;flex-wrap:wrap;gap:1.2rem}small,.muted{color:#435662}
.lane{display:grid;grid-template-columns:repeat(auto-fill,minmax(min(23rem,100%),1fr));gap:.75rem}
.card,details.panel{background:#fff;border:1px solid #d5e0e5;border-radius:.5rem;padding:.85rem 1rem;overflow-wrap:anywhere}
.card:target{outline:2px solid #1454a0}.card p{margin:.4rem 0}.card code{font-size:.84rem}
.chart{overflow:auto;background:white;border:1px solid #d5e0e5;border-radius:.5rem}
.line{display:grid;grid-template-columns:16rem minmax(28rem,1fr);align-items:center;border-bottom:1px solid #dde5e8;min-height:2.4rem}
.line:last-child{border-bottom:0}.line>*{padding:.35rem .7rem}.axis{display:flex;justify-content:space-between}
.track{padding:0;margin:0 .7rem;height:1.45rem;position:relative;background:repeating-linear-gradient(90deg,#d9e3e7 0 1px,transparent 1px 25%)}
.bar{position:absolute;height:.69rem;top:.28rem;min-width:2px;border-radius:.12rem}.actual{background:#536478}.implementer{background:#1671a0}.verifier{background:#a14911}
.baseline{background:#88949b;height:2px;top:1.15rem}.critical{font-weight:700}
.panel{margin-top:1.25rem}.panel li{margin:.4rem 0}
@media print{body{padding:0;background:#fff}.chart{overflow:visible}.line{break-inside:avoid;grid-template-columns:12rem 1fr}.bar{print-color-adjust:exact}}
</style></head>
<body>
<nav aria-label="Plan reports"><a href="board.html">Board</a><a href="gantt.html">Gantt</a><a href="schedule.json">Full schedule</a><a href="report.json">Report JSON</a><a href="diagnostics.json">Diagnostics</a><a href="schedule.csv">CSV</a></nav>
<h1>{{.Title}}</h1>
<p>As of <time>{{stamp .AsOfPtr}}</time> · {{index .Workers "implementer"}} implementer slots · {{index .Workers "verifier"}} verifier slots · {{.Policy}}</p>
{{if or .Window.Start .Window.End}}<p>Report window {{if .Window.Start}}from {{stamp .Window.Start}} {{end}}{{if .Window.End}}until {{stamp .Window.End}}{{end}}</p>{{end}}
{{if .BaselineDate}}<p>Compared with the {{.BaselineDate}} baseline.</p>{{end}}
{{if .Milestones}}<h2>Milestones</h2><ul>{{range .Milestones}}<li>{{.Label}} · {{if .Date}}{{stamp .Date}}{{else}}Undated{{end}}{{with index $.MilestoneLinks .ID}} · <a href="{{.URL}}">{{.Label}}</a>{{end}}</li>{{end}}</ul>{{end}}
{{if .Gantt}}
{{if .Cards}}
<p class="muted">Blue shows implementation, brown verification, dark grey observed work, and the thin grey line the baseline. Dates are UTC.</p>
<div class="chart" aria-label="Task timeline">
<div class="line"><strong>Task</strong><div class="axis">{{range .Axis}}<small>{{.}}</small>{{end}}</div></div>
{{range .Cards}}<div class="line">
<a href="board.html#{{.Anchor}}" {{if .Critical}}class="critical"{{end}} title="{{.Title}}">{{.Label}}</a>
<div class="track" aria-label="{{stamp .Start}} to {{stamp .End}}">{{range .Bars}}<span class="bar {{.Kind}}" style="{{.Style}}" title="{{.Label}}"></span>{{end}}</div>
</div>{{end}}</div>
{{else}}<p>No dated intervals are visible in this window.</p>{{end}}
{{else}}
{{range .Lanes}}<section><h2>{{.Name}} <small>({{len .Cards}})</small></h2><div class="lane">
{{range .Cards}}<article class="card" id="{{.Anchor}}">
<h3>{{if .URL}}<a href="{{.URL}}">{{.Label}}</a>{{else}}{{.Label}}{{end}} · {{.Title}}</h3>
<p class="muted">{{.Project}}{{if .ProjectTitle}} · {{.ProjectTitle}}{{end}} · Priority {{.Priority}}{{if .DependencyOnly}} · Cross-project prerequisite{{end}}</p>
{{if .Start}}<p>{{if .FinishForecast}}Forecast{{else if eq .Kind "forecast"}}Partial forecast{{else}}Observed{{end}} {{stamp .Start}} to {{stamp .End}}{{if .TimingSource}} · {{.TimingSource}}{{end}}{{if .Critical}} · Critical path{{end}}</p>{{else}}<p>No dated interval.</p>{{end}}
{{with .Planning}}{{with .Estimate}}<p>Implementation estimate {{.Duration}} · {{.By}} · {{.At}}</p>{{end}}{{with .VerificationEstimate}}<p>Verification estimate {{.Duration}} · {{.By}} · {{.At}}</p>{{end}}{{if .BlockedBy}}<p>Source blocker {{.BlockedBy}}</p>{{end}}{{end}}
{{if .WaitGate}}<p>Waiting for {{.WaitGate.Kind}} · {{.WaitGate.Value}}{{if .RetryAt}} · Retry after {{.RetryAt}}{{end}}</p>{{end}}
{{if .RequiredResources}}<p>Shared resources · {{join .RequiredResources ", "}}</p>{{end}}
{{range $role, $resources := .RoleResources}}{{if $resources}}<p>{{$role}} resources · {{join $resources ", "}}</p>{{end}}{{end}}
{{if .Unresolved}}<p>Execution issues · {{join .Unresolved "; "}}</p>{{end}}
{{if .ForecastConditions}}<p>Additional gates · {{join .ForecastConditions ", "}}</p>{{end}}
{{if .Links}}<p>Depends on {{range .Links}}{{if .URL}}<a href="{{.URL}}">{{.Label}}</a> {{else}}{{.Label}} {{end}}{{end}}</p>{{end}}
{{with .Baseline}}<p>Baseline {{.PlannedStart}} to {{.PlannedEnd}}</p>{{end}}
</article>{{end}}</div></section>{{else}}<p>No tasks are visible.</p>{{end}}
{{end}}
{{if .Diagnostics}}<details class="panel"><summary>{{len .Diagnostics}} plan diagnostics</summary><ul>{{range .Diagnostics}}<li>{{.Task}} {{.Role}} · {{.Code}} · {{.Message}}</li>{{end}}</ul></details>{{end}}
<details class="panel"><summary>Source observations</summary><ul>{{range .Sources}}<li>{{.Product}} · Revision {{.Revision}}{{if .Commit}} · <code>{{.Commit}}</code>{{end}}</li>{{end}}</ul></details>
</body></html>
`))

func (p page) AsOfPtr() *time.Time { return &p.AsOf }
