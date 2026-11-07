package console

import (
	"aplec/internal/logs"
	"context"
	"fmt"
	"strings"

	"github.com/gdamore/tcell/v2"
	"github.com/rivo/tview"
)

type boardLogResult struct {
	seq       uint64
	key, text string
}
type boardLogReader func(context.Context, logs.Options) ([]logs.Event, error)

func (b *cardBoard) showLogs() {
	key := b.panes[b.focus].Selected()
	if b.mode == "details" {
		key = b.detailKey
	}
	if _, ok := b.frame.detail(key); !ok {
		return
	}
	b.mode, b.detailKey = "logs", key
	b.logSeq++ // Opening another view invalidates an earlier in-flight result.
	if b.logBusy && b.logCancel != nil {
		b.logCancel()
	}
	v := tview.NewTextView().SetDynamicColors(true).SetScrollable(true).SetWrap(true).SetText("Reading retained evidence...")
	v.SetBorder(true).SetTitle(" Task logs (last 50 events) | canonical != provider success | Esc return ")
	b.overlay = v
	b.openOverlay(v)
	b.readLogs(key)
}

func (b *cardBoard) readLogs(key string) {
	if b.logBusy {
		b.logPendingKey = key
		return
	}
	var selected *Row
	for _, r := range b.frame.view.Tasks {
		if rowKey(r) == key {
			copy := r
			selected = &copy
			break
		}
	}
	if selected == nil {
		b.closeOverlay()
		return
	}
	b.logSeq++
	b.logBusy = true
	seq := b.logSeq
	opts := logs.Options{Stores: []string{selected.StorePath}, Tasks: []string{selected.TaskID}, Tail: 50, ExpectedStoreIDs: map[string]string{selected.StorePath: selected.StoreID}}
	base := b.logContext
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithCancel(base)
	b.logCancel = cancel
	finished := make(chan struct{})
	b.logFinished = finished
	read := b.logReader
	if read == nil {
		read = logs.ReadContext
	}
	go func() {
		defer close(finished)
		defer cancel()
		events, err := read(ctx, opts)
		var text strings.Builder
		fmt.Fprintf(&text, "Source: %s | ID %s | task %s\nObservation of retained evidence; execution events do not establish completion.\nUse the log command with a larger --tail for older attempts.\n\n", clean(selected.StorePath), clean(selected.StoreID), clean(selected.TaskID))
		if err != nil {
			fmt.Fprintf(&text, "INSPECTION ERROR: %s\n", clean(err.Error()))
		}
		if len(events) == 0 {
			text.WriteString("No retained events found.\n")
		}
		for _, e := range events {
			kind := "execution"
			if e.Canonical {
				kind = "canonical task history"
			}
			attempt := "unknown"
			if e.Attempt > 0 {
				attempt = fmt.Sprint(e.Attempt)
			}
			fmt.Fprintf(&text, "[%s] %s | %s | %s | role %s | attempt %s\n", kind, clean(e.Timestamp), clean(e.Level), clean(e.Kind), clean(e.Role), attempt)
			if e.SessionID != "" || e.InvocationID != "" {
				fmt.Fprintf(&text, "  session: %s | invocation: %s\n", clean(e.SessionID), clean(e.InvocationID))
			}
			fmt.Fprintf(&text, "  %s\n  source: %s\n", clean(e.Message), clean(e.SourcePath))
		}
		result := boardLogResult{seq, key, tview.Escape(text.String())}
		select {
		case b.logResults <- result:
			b.app.QueueEvent(tcell.NewEventKey(tcell.KeyF23, 0, 0))
		default:
		}
	}()
}
