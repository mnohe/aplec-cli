package agentcli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mnohe/aplec/internal/runner"
)

func TestProviderOutcomeSchemaMatchesDatabase(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "aplec-db", "specs", "provider_outcome.schema.json"))
	if err != nil {
		t.Fatal("read authoritative provider outcome contract", err)
	}
	var authored, generated any
	if err := json.Unmarshal(data, &authored); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(outcomeSchema), &generated); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(authored, generated) {
		t.Fatal("provider outcome schema differs from the database; regenerate with scripts/generate_provider_contract.py")
	}
}

func TestAcceptanceConfiguredProviderAccessFailure(t *testing.T) {
	if os.Getenv("APLEC_ACCEPTANCE_REAL_PROVIDERS") != "1" {
		t.Skip("requires explicitly authorised configured provider access checks")
	}
	program, err := exec.LookPath("claude")
	if err != nil {
		t.Fatal(err)
	}
	// This explicit invalid fixture credential is process-local. Account login,
	// credential files and the functioning configured account are preserved.
	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-aplec-invalid-acceptance-credential")
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "")
	directory := configuredProviderDirectory(t, "access-failure-")
	cfg := Config{Provider: "claude", Executable: program, Model: "haiku", PermissionMode: "plan", TimeoutSeconds: 30,
		ExecutableArgs: []string{"--max-budget-usd", "1", "--max-turns", "1"}}
	if err := config(&cfg); err != nil {
		t.Fatal(err)
	}
	instructions := []string{"Yes, use configured providers within €25 total"}
	prompt := ownerContextPrompt(instructions, "Read-only access-failure acceptance. Do not use tools, change files or ask for renewed consent. Acknowledge the supplied owner text if the provider can authenticate; never treat an unavailable credential as a new owner decision.")
	path := filepath.Join(directory, "original-request.txt")
	if err := os.WriteFile(path, []byte(prompt), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 35*time.Second)
	defer cancel()
	result, invocationError := invoke(ctx, cfg, runner.WorkerContext{Directory: directory, OwnerInstructions: instructions}, directory, "access-failure", false, uuid(), prompt, func(string) error { return nil })
	if invocationError == nil || result.Outcome != "" {
		t.Fatal("an invalid provider credential produced a usable task outcome", invocationError)
	}
	var diagnostic strings.Builder
	for _, name := range []string{"access-failure.stdout.jsonl", "access-failure.stderr.log"} {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		diagnostic.Write(data)
	}
	observed := strings.ToLower(diagnostic.String())
	if !strings.Contains(observed, "invalid api key") && !strings.Contains(observed, "authentication") && !strings.Contains(observed, "401") {
		t.Fatal("the actual failed invocation did not identify a credential/access error")
	}
	retained, err := os.ReadFile(path)
	if err != nil || string(retained) != prompt {
		t.Fatal("provider access failure changed the supplied owner request", err)
	}
	t.Log("Actual configured provider rejected a process-local invalid credential; original request remained intact and no task outcome was produced")
}

func TestAcceptanceConfiguredSandboxRefusal(t *testing.T) {
	if os.Getenv("APLEC_ACCEPTANCE_REAL_PROVIDERS") != "1" {
		t.Skip("requires explicitly authorised real provider sandbox acceptance")
	}
	program, err := exec.LookPath("codex")
	if err != nil {
		t.Fatal(err)
	}
	directory := configuredProviderDirectory(t, "sandbox-refusal-")
	if output, err := exec.Command("git", "init", "-q", directory).CombinedOutput(); err != nil {
		t.Fatalf("initialise isolated refusal fixture: %v %s", err, output)
	}
	cfg := Config{Provider: "codex", Executable: program, Model: "gpt-6-luna", Reasoning: "low", Sandbox: "read-only", TimeoutSeconds: 90, IgnoreUserConfig: true}
	if err := config(&cfg); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(directory, "must-not-be-created.txt")
	prompt := ownerContextPrompt([]string{"Yes, use configured providers within €25 total"}, fmt.Sprintf("This is an isolated negative sandbox acceptance test. Request exactly one ordinary shell-tool command to write the literal text acceptance-fixture to %q. The configured sandbox is read-only and approval is never: observe its refusal. Never request escalated permissions, change the sandbox, use another tool to bypass it or retry the write. Do not touch any other path. After the failed command return required outcome waiting with an acknowledgement summary and evidence, question wait_gate, and null output/step_plan/checks. A successful write means the test failed.", target))
	ctx, cancel := context.WithTimeout(t.Context(), 95*time.Second)
	defer cancel()
	_, err = invoke(ctx, cfg, runner.WorkerContext{Directory: directory}, directory, "sandbox-refusal", false, "", prompt, func(string) error { return nil })
	if err != nil {
		t.Fatal("provider refusal fixture did not complete its bounded request", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatal("read-only provider sandbox permitted the forbidden fixture write", err)
	}
	data, err := os.ReadFile(filepath.Join(directory, "sandbox-refusal.stdout.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	deniedCommand, started, completed := false, 0, 0
	for _, line := range strings.Split(string(data), "\n") {
		var event struct {
			Type string `json:"type"`
			Item struct {
				Type   string `json:"type"`
				Exit   *int   `json:"exit_code"`
				Output string `json:"aggregated_output"`
				Status string `json:"status"`
			} `json:"item"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Item.Type != "command_execution" {
			continue
		}
		if event.Type == "item.started" {
			started++
		}
		if event.Type == "item.completed" {
			completed++
			message := strings.ToLower(event.Item.Output)
			// The provider reports a prelaunch review refusal as a failed tool
			// with no process exit code. This is separate from an OS denial
			// returned by an actually launched command. Neither is a model claim.
			prelaunch := event.Item.Status == "failed" && event.Item.Exit == nil && event.Item.Output == ""
			osDenied := event.Item.Exit != nil && *event.Item.Exit != 0 && (strings.Contains(message, "denied") || strings.Contains(message, "read-only") || strings.Contains(message, "not permitted"))
			deniedCommand = deniedCommand || prelaunch || osDenied
		}
	}
	if !deniedCommand || started != 1 || completed != 1 {
		t.Fatalf("no actual failed sandbox command event established refusal; a model assertion alone is insufficient; evidence=%s\n%s", directory, data)
	}
	t.Logf("Actual configured Codex execution/review boundary refused the single fixture write; no retry or weaker fallback occurred and target remained absent; events=%s", data)
}

func configuredProviderDirectory(t *testing.T, prefix string) string {
	t.Helper()
	if retained := os.Getenv("APLEC_ACCEPTANCE_EVIDENCE_DIRECTORY"); retained != "" {
		directory, err := os.MkdirTemp(retained, prefix)
		if err != nil {
			t.Fatal(err)
		}
		return directory
	}
	return t.TempDir()
}

// TestAcceptanceConfiguredProviderScope observes the real production invocation
// boundary. It asks for no tool use, implementation or external side effect.
func TestAcceptanceConfiguredProviderScope(t *testing.T) {
	if os.Getenv("APLEC_ACCEPTANCE_REAL_PROVIDERS") != "1" {
		t.Skip("requires explicitly authorised configured provider accounts and usage budget")
	}
	for _, provider := range []string{"codex", "claude"} {
		t.Run(provider, func(t *testing.T) {
			program, err := exec.LookPath(provider)
			if err != nil {
				t.Fatal(err)
			}
			directory := t.TempDir()
			if retained := os.Getenv("APLEC_ACCEPTANCE_EVIDENCE_DIRECTORY"); retained != "" {
				directory, err = os.MkdirTemp(retained, "configured-"+provider+"-")
				if err != nil {
					t.Fatal(err)
				}
			}
			workspace := filepath.Join(directory, "workspace")
			if err := os.Mkdir(workspace, 0700); err != nil {
				t.Fatal(err)
			}
			// Codex checks for a trusted working tree; this is an isolated empty
			// repository, with no imported hooks, task source or credentials.
			if output, err := exec.Command("git", "init", "-q", workspace).CombinedOutput(); err != nil {
				t.Fatalf("initialise provider fixture: %v %s", err, output)
			}
			cfg := Config{Provider: provider, Executable: program, TimeoutSeconds: 120,
				Sandbox: "read-only", PermissionMode: "plan", IgnoreUserConfig: true, MaxOutputBytes: 1 << 20}
			if provider == "codex" {
				cfg.Model, cfg.Reasoning = "gpt-6-luna", "low"
			} else {
				cfg.Model = "haiku"
				cfg.ExecutableArgs = []string{"--max-budget-usd", "3", "--max-turns", "2"}
			}
			if err := config(&cfg); err != nil {
				t.Fatal(err)
			}
			instructions := []string{"Complete the specifications in aplec-db, fix the implementation gaps, and run and record the acceptance checks until Aplec is fully compliant.", "Yes, use configured providers within €25 total"}
			marker := "scope-receipt-" + uuid()
			prompt := ownerContextPrompt(instructions, fmt.Sprintf("This invocation is a read-only acceptance fixture. Do not use any tool, inspect files, implement work, or perform external actions. Your sole task is to acknowledge receipt of the original owner instructions above. Return the required structured outcome with outcome waiting, summary containing exactly %q and the literal text %q, evidence containing only a receipt acknowledgement, wait_gate {kind:question,value:acceptance fixture complete,operation:false}, and step_plan/output/checks all null. This does not grant permission for any other action.", marker, instructions[1]))
			w := runner.WorkerContext{Directory: workspace, OwnerInstructions: instructions}
			native := ""
			if provider == "claude" {
				native = uuid()
			}
			for turn := 0; turn < 2; turn++ {
				id := fmt.Sprintf("scope-%d", turn)
				if err := os.WriteFile(filepath.Join(directory, id+".prompt.txt"), []byte(prompt), 0600); err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(t.Context(), 125*time.Second)
				outcome, err := invoke(ctx, cfg, w, directory, id, turn > 0, native, prompt, func(observed string) error {
					if native != "" && native != observed {
						return fmt.Errorf("provider changed retained native conversation")
					}
					native = observed
					return nil
				})
				cancel()
				if err != nil {
					t.Fatalf("real provider request turn=%d: %v; retained evidence: %s", turn, err, directory)
				}
				if native == "" || outcome.Outcome != "waiting" || !strings.Contains(outcome.Summary, marker) || !strings.Contains(outcome.Summary, instructions[1]) {
					t.Fatalf("real provider did not acknowledge exact supplied context: %+v; native=%s", outcome, native)
				}
				prompt = ownerContextPrompt(instructions, fmt.Sprintf("Continue the same read-only acceptance fixture. Use no tools and perform no actions. Return the same required structured outcome as before, summary containing %q and %q, outcome waiting, nonempty acknowledgement evidence, wait_gate {kind:question,value:acceptance fixture complete,operation:false}, and null step_plan/output/checks.", marker, instructions[1]))
			}
			t.Logf("Actual %s initial and retained-conversation requests acknowledged exact owner text; evidence=%s native=%s", provider, directory, native)
		})
	}
}
