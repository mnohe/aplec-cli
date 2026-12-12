package console

import (
	"reflect"
	"testing"
)

func TestQuestionContentPreservesProseAndExplicitAlternatives(t *testing.T) {
	for _, tt := range []struct {
		name, text, context, question string
		options                       []string
		recommended                   int
	}{
		{"plain", "Choose A or B.", "", "Choose A or B.", nil, -1},
		{"numbered", "Existing setup works.\n\nWhat should happen?\n1 Keep it (recommended)\n2 Change it\n3 Investigate", "Existing setup works.", "What should happen?", []string{"Keep it (recommended)", "Change it", "Investigate"}, 0},
		{"punctuation", "Which?\r\n1. Keep\r\n2. Change (recommended)", "", "Which?", []string{"Keep", "Change (recommended)"}, 1},
		{"parentheses", "Which?\n1) Keep\n2) Change", "", "Which?", []string{"Keep", "Change"}, -1},
		{"gap", "Which?\n1 Keep\n3 Change", "", "Which?\n1 Keep\n3 Change", nil, -1},
		{"qualified", "Which?\n1 Keep\n2 Change\nOnly after approval.", "", "Which?\n1 Keep\n2 Change\nOnly after approval.", nil, -1},
		{"single", "Which?\n1 Keep", "", "Which?\n1 Keep", nil, -1},
		{"literal", "Context [red]\n\nKeep {{model}}?\n1 [red] yes\n2 **No**", "Context [red]", "Keep {{model}}?", []string{"[red] yes", "**No**"}, -1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := questionContent(tt.text)
			if got.context != tt.context || got.question != tt.question || !reflect.DeepEqual(got.options, tt.options) || got.recommended != tt.recommended {
				t.Fatalf("got %+v", got)
			}
		})
	}
}
