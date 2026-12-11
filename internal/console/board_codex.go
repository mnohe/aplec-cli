package console

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/mnohe/aplec/internal/processutil"
)

type codexSessionList struct {
	Data []struct {
		ID        string `json:"id"`
		Cwd       string `json:"cwd"`
		Preview   string `json:"preview"`
		Model     string `json:"model"`
		Reasoning string `json:"reasoningEffort"`
	} `json:"data"`
	NextCursor *string `json:"nextCursor"`
}

func codexSessionMetadata(ctx context.Context, executable, directory, id string, prefix ...string) (boardSession, error) {
	var result codexSessionList
	params := map[string]any{"includedThreadIds": []string{id}, "sourceKinds": []string{"cli", "vscode", "exec", "appServer", "unknown"}, "limit": 1}
	if err := codexMetadataRequest(ctx, executable, directory, "thread/list", params, &result, prefix...); err != nil {
		return boardSession{}, err
	}
	if len(result.Data) != 1 || result.Data[0].ID != id {
		return boardSession{}, fmt.Errorf("Codex session %s was not found", id)
	}
	s := result.Data[0]
	return boardSession{NativeSessionID: s.ID, Model: s.Model, Reasoning: s.Reasoning}, nil
}

func findCodexBoardSession(ctx context.Context, executable, directory, marker string, prefix ...string) (boardSession, error) {
	params := map[string]any{"cwd": directory, "sourceKinds": []string{"cli"}, "limit": 100, "sortKey": "created_at"}
	var found *boardSession
	for page := 0; page < 10; page++ {
		var result codexSessionList
		if err := codexMetadataRequest(ctx, executable, directory, "thread/list", params, &result, prefix...); err != nil {
			return boardSession{}, err
		}
		for _, s := range result.Data {
			if sameLocalPath(s.Cwd, directory) && strings.Contains(s.Preview, "[Aplec "+marker+"]") {
				if !validBoardSessionID(s.ID) {
					return boardSession{}, fmt.Errorf("invalid Codex native session ID")
				}
				if found != nil && found.NativeSessionID != s.ID {
					return boardSession{}, fmt.Errorf("multiple interactive sessions matched this task launch")
				}
				found = &boardSession{NativeSessionID: s.ID, Model: s.Model, Reasoning: s.Reasoning}
			}
		}
		if result.NextCursor == nil {
			break
		}
		params["cursor"] = *result.NextCursor
	}
	if found == nil {
		return boardSession{}, fmt.Errorf("interactive session did not retain the Aplec launch marker")
	}
	return *found, nil
}

// Metadata requests are bounded and use no model turns. Stderr is deliberately
// excluded from protocol parsing; provider messages cannot masquerade as replies.
func codexMetadataRequest(ctx context.Context, executable, directory, method string, params any, dest any, prefix ...string) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, append(append([]string{}, prefix...), "app-server")...)
	processutil.HideWindow(cmd)
	cmd.Dir = directory
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err = cmd.Start(); err != nil {
		return err
	}
	defer func() { in.Close(); _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	encoder := json.NewEncoder(in)
	scanner := bufio.NewScanner(out)
	scanner.Buffer(make([]byte, 4096), 8*1024*1024)
	request := func(id int, method string, params any, result any) error {
		if err := encoder.Encode(map[string]any{"id": id, "method": method, "params": params}); err != nil {
			return err
		}
		for scanner.Scan() {
			var reply struct {
				ID     *int            `json:"id"`
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &reply); err != nil {
				return fmt.Errorf("invalid Codex metadata response: %w", err)
			}
			if reply.ID == nil || *reply.ID != id {
				continue
			}
			if reply.Error != nil {
				return fmt.Errorf("Codex %s: %s", method, reply.Error.Message)
			}
			return json.Unmarshal(reply.Result, result)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := scanner.Err(); err != nil {
			return err
		}
		return fmt.Errorf("Codex metadata connection ended before %s completed", method)
	}
	var initialized map[string]any
	if err = request(1, "initialize", map[string]any{"clientInfo": map[string]string{"name": "aplec_board", "version": "1"}}, &initialized); err != nil {
		return err
	}
	if err = encoder.Encode(map[string]any{"method": "initialized"}); err != nil {
		return err
	}
	return request(2, method, params, dest)
}
