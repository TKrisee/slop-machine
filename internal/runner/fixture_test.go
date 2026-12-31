package runner

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// codexProcess is the stand-in Codex's app server.
func codexProcess() {
	scanner := bufio.NewScanner(os.Stdin)
	writer := json.NewEncoder(os.Stdout)
	threadSeq, turnSeq := 0, 0
	var rejectedThread, silentThread string
	threadTemps := make(map[string]string)
	for scanner.Scan() {
		var req struct {
			ID     json.RawMessage
			Method string
			Params struct {
				ThreadID, TurnID, ExpectedTurnID, ApprovalPolicy, Sandbox, Cursor, DeveloperInstructions, CWD string
				Ephemeral                                                                                     bool
				Config                                                                                        struct {
					Features   map[string]bool
					MCPServers map[string]map[string]any `json:"mcp_servers"`
					WebSearch  string                    `json:"web_search"`
					Shell      struct {
						Inherit string
						Set     map[string]string
					} `json:"shell_environment_policy"`
					Skills struct {
						Instructions *bool `json:"include_instructions"`
						Bundled      map[string]any
					}
					Projects map[string]struct {
						TrustLevel string `json:"trust_level"`
					}
				}

				OutputSchema struct {
					Properties map[string]struct{ Type string }
				}
				Input         []struct{ Text string }
				SandboxPolicy struct {
					Type                                                string
					NetworkAccess, ExcludeSlashTmp, ExcludeTmpdirEnvVar bool
					WritableRoots                                       []string
				}
			}
		}
		if json.Unmarshal(scanner.Bytes(), &req) != nil {
			os.Exit(90)
		}
		reply := func(result any) {
			if writer.Encode(map[string]any{"id": req.ID, "result": result}) != nil {
				os.Exit(91)
			}
		}
		thread := req.Params.ThreadID
		turn := req.Params.TurnID
		notify := func(method string, extra map[string]any) {
			extra["threadId"], extra["turnId"] = thread, turn
			if writer.Encode(map[string]any{"method": method, "params": extra}) != nil {
				os.Exit(92)
			}
		}
		complete := func(status string, detail any) {
			notify("turn/completed", map[string]any{"turn": map[string]any{"id": turn, "status": status, "error": detail}})
		}
		final := func(input string) {
			answer, _ := json.Marshal(map[string]string{"echo": input})
			notify("item/completed", map[string]any{"item": map[string]string{"id": "final", "type": "agentMessage", "phase": "final_answer", "text": string(answer)}})
			complete("completed", nil)
		}
		record := func(what string) {
			file := os.Getenv("SLOP_MACHINE_FIXTURE_LEFT")
			if before, _ := os.ReadFile(file); file != "" && os.WriteFile(file, append(before, what+"\n"...), 0o600) != nil {
				os.Exit(94)
			}
		}
		p := req.Params
		switch req.Method {
		case "initialize":
			reply(struct{}{})
		case "initialized":
		case "config/read":
			servers := map[string]any{"synthetic": map[string]bool{"enabled": true}}
			if p.CWD != "" { // then with the servers the folder's own settings bring
				servers["repository"] = map[string]bool{"enabled": true}
			}
			reply(map[string]any{"config": map[string]any{"mcp_servers": servers}})
		case "thread/start":
			if p.Config.MCPServers["synthetic"]["enabled"] != false {
				os.Exit(97)
			}
			if p.Config.Skills.Instructions == nil || *p.Config.Skills.Instructions || p.Config.Skills.Bundled["enabled"] != false {
				os.Exit(96)
			}
			// Codex refuses a server it doesn't know, and starts one it knows that
			// isn't switched off. It reads a folder's settings only if it trusts it.
			untrusted := p.Config.Projects[p.CWD].TrustLevel == "untrusted"
			if enabled, set := p.Config.MCPServers["repository"]["enabled"]; set == untrusted || enabled == true {
				os.Exit(85)
			}
			delete(p.Config.MCPServers, "repository")
			if p.DeveloperInstructions == "proxy fixture" {
				config := p.Config.MCPServers["agentchat"]
				headers, _ := config["http_headers"].(map[string]any)
				if len(p.Config.MCPServers) != 2 || config["enabled"] != true ||
					config["default_tools_approval_mode"] != "approve" ||
					headers["Authorization"] != "Bearer syntheticOnlyFixtureKey" {
					os.Exit(98)
				}
			}
			if p.DeveloperInstructions == "run_check proxy fixture" {
				config := p.Config.MCPServers["agentchat"]
				if len(p.Config.MCPServers) != 2 || config["tool_timeout_sec"] != float64(750) {
					os.Exit(92)
				}
			}
			outside := strings.HasPrefix(p.DeveloperInstructions, "run_host_command fixture")
			if outside && p.Config.MCPServers["agentchat"]["enabled"] != true {
				os.Exit(92)
			}
			// Codex keeps its own shell, except where only the app's tool is safe.
			shell, set := p.Config.Features["shell_tool"]
			if off := outside && runtime.GOOS == "windows"; shell || set != off {
				os.Exit(92)
			}
			// The operator's own MCP servers never reach an agent.
			if enabled, set := p.Config.MCPServers["synthetic"]["enabled"]; !set || enabled != false {
				os.Exit(87)
			}
			switch p.DeveloperInstructions {
			case "worker launch path fixture":
				if filepath.SplitList(p.Config.Shell.Set["PATH"])[0] != os.Getenv("SLOP_MACHINE_FIXTURE_TOOL_DIR") ||
					p.Config.Shell.Set["SLOP_MACHINE_FIXTURE_PRIVATE_ENV"] != "" || p.Config.Shell.Inherit != "none" {
					os.Exit(92)
				}
			case "read-only shell path fixture":
				if p.Config.Shell.Inherit != "" || len(p.Config.Shell.Set) != 1 || filepath.SplitList(p.Config.Shell.Set["PATH"])[0] != os.Getenv("SLOP_MACHINE_FIXTURE_TOOL_DIR") {
					os.Exit(92)
				}
			}
			if p.Config.Shell.Inherit != "" && (p.Config.Shell.Inherit != "none" || !filepath.IsAbs(p.Config.Shell.Set["HOME"]) || !filepath.IsAbs(p.Config.Shell.Set["TMPDIR"]) ||
				p.Config.Projects[p.CWD].TrustLevel != "untrusted") {
				os.Exit(89)
			}
			if !p.Ephemeral || p.ApprovalPolicy != "never" || p.Sandbox != "read-only" {
				os.Exit(93)
			}
			threadSeq++
			threadID := fmt.Sprintf("thread-%d-%d", os.Getpid(), threadSeq)
			threadTemps[threadID] = p.Config.Shell.Set["TMPDIR"]
			if p.DeveloperInstructions == "reject unsubscribe" {
				rejectedThread = threadID
			}
			if p.DeveloperInstructions == "never cleans" {
				silentThread = threadID
			}
			reply(map[string]any{"thread": map[string]string{"id": threadID}})
		case "thread/backgroundTerminals/clean":
			delete(threadTemps, thread)
			if thread != silentThread {
				reply(struct{}{})
			}
		case "thread/unsubscribe":
			if threadTemps[thread] != "" { // a writable thread's servers have to end first
				os.Exit(95)
			}
			if thread == rejectedThread {
				if writer.Encode(map[string]any{"id": req.ID, "error": map[string]any{"code": -32601, "message": "synthetic unsubscribe rejection"}}) != nil {
					os.Exit(96)
				}
			} else {
				record("let go of " + thread)
				reply(map[string]string{"status": "unsubscribed"})
			}
		case "turn/start":
			policy := p.SandboxPolicy
			workspaceWrite := policy.Type == "workspaceWrite" && policy.ExcludeSlashTmp && policy.ExcludeTmpdirEnvVar && len(policy.WritableRoots) != 0 && policy.WritableRoots[0] == p.CWD
			if workspaceWrite {
				temp := threadTemps[thread]
				workspaceWrite = len(policy.WritableRoots) == 3 && policy.WritableRoots[2] == temp && strings.HasPrefix(filepath.Base(filepath.Dir(temp)), "ac-")
			}
			hostCommands := workspaceWrite && len(p.Input) == 1 && p.Input[0].Text == "host-command-policy"
			if p.ApprovalPolicy != "never" || (policy.NetworkAccess && !hostCommands) || len(p.Input) != 1 || p.OutputSchema.Properties["echo"].Type != "string" ||
				(policy.Type != "readOnly" && !workspaceWrite) {
				os.Exit(94)
			}
			turnSeq++
			turn = fmt.Sprintf("turn-%d", turnSeq)
			switch input := p.Input[0].Text; input {
			case "metered":
				notify("item/started", map[string]any{"item": map[string]any{"id": "command-1", "type": "commandExecution", "command": "private fixture command", "status": "inProgress"}})
				notify("error", map[string]any{"willRetry": true, "error": map[string]string{"message": "private fixture error"}})
				notify("item/completed", map[string]any{"item": map[string]any{"id": "command-1", "type": "commandExecution", "command": "private fixture command", "status": "completed", "exitCode": 0, "durationMs": 123}})
				final("done")
			case "pending":
			case "helpers":
				starts := func(by, helper string) {
					_ = writer.Encode(map[string]any{"method": "item/started", "params": map[string]any{"threadId": by, "item": map[string]string{"id": "call", "type": "subAgentActivity", "agentThreadId": helper}}})
					_ = writer.Encode(map[string]any{"method": "turn/started", "params": map[string]any{"threadId": helper, "turn": map[string]string{"id": "turn of " + helper}}})
				}
				starts(thread, "helper")
				starts("helper", "helper's helper")
				starts("helper", thread) // it writes to the agent
				_ = writer.Encode(map[string]any{"method": "turn/completed", "params": map[string]any{"threadId": "helper", "turn": map[string]string{"id": "turn of helper", "status": "completed"}}})
				final("done")
			case "host-command-policy":
				if !hostCommands || !policy.NetworkAccess || p.ApprovalPolicy != "never" {
					os.Exit(92)
				}
				final("done")
			case "generate-image":
				// A 1x1 PNG, saved where Codex keeps a thread's images.
				pixels := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xff\xff?\x00\x05\xfe\x02\xfe\xa7\x35\x81\x84\x00\x00\x00\x00IEND\xaeB`\x82")
				saved := filepath.Join(os.Getenv("CODEX_HOME"), "generated_images", thread, "call-1.png")
				if os.MkdirAll(filepath.Dir(saved), 0700) != nil || os.WriteFile(saved, pixels, 0600) != nil {
					os.Exit(94)
				}
				notify("item/completed", map[string]any{"item": map[string]string{"id": "call-1", "type": "imageGeneration", "status": "completed", "savedPath": saved}})
				final("image")
			case "retry-limit":
				notify("error", map[string]any{"willRetry": true, "error": map[string]string{"codexErrorInfo": "rateLimitExceeded"}})
				final("recovered")
			case "limit":
				complete("failed", map[string]string{"codexErrorInfo": "usageLimitExceeded"})
			case "malformed":
				complete("completed", nil)
			default:
				final(input)
			}
			reply(map[string]any{"turn": map[string]string{"id": turn}})
		case "turn/steer":
			turn = p.ExpectedTurnID
			reply(map[string]string{"turnId": turn})
			final(p.Input[0].Text)
		case "turn/interrupt":
			record("stopped " + turn)
			reply(struct{}{})
			complete("interrupted", nil)
		case "model/list":
			if p.Cursor == "second" {
				reply(map[string]any{"data": []map[string]string{{"id": "second"}}, "nextCursor": nil})
			} else {
				reply(map[string]any{"data": []map[string]string{{"id": "first"}}, "nextCursor": "second"})
			}
		case "account/rateLimits/read":
			reply(map[string]any{"rateLimits": nil})
		case "account/read":
			reply(map[string]any{"account": nil})
		default:
			os.Exit(99)
		}
	}
	os.Exit(0)
}
