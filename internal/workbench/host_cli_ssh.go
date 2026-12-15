package workbench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/sshbridge"
)

const sshBridgeCLIUsage = `Usage:
  cage ssh status [--json]
  cage ssh enable [--all] [--host <alias>...] [--deny <alias>...] [--replace] [--json]
  cage ssh disable [--json]
  cage ssh sync [--all] [--host <alias>...] [--deny <alias>...] [--replace] [--json]

Manage Host SSH Bridge: inspect host ~/.ssh/config aliases, approve hosts for
sanitized sync into the Sandbox VM, and push updates over the VM SSH channel.
Host private keys are never copied automatically; place needed keys manually in
~/.claude-cage/ssh/keys/.
`

type sshCLIFlags struct {
	jsonOut bool
	all     bool
	replace bool
	hosts   []string
	denies  []string
}

func parseSSHCLIFlags(args []string, allowSelection bool) (sshCLIFlags, error) {
	var f sshCLIFlags
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--json":
			f.jsonOut = true
		case arg == "--all" && allowSelection:
			f.all = true
		case arg == "--replace" && allowSelection:
			f.replace = true
		case arg == "--host" && allowSelection:
			if i+1 >= len(args) {
				return f, errors.New("--host 需要指定一个 SSH Host 别名")
			}
			i++
			f.hosts = append(f.hosts, splitCommaList(args[i])...)
		case strings.HasPrefix(arg, "--host=") && allowSelection:
			f.hosts = append(f.hosts, splitCommaList(strings.TrimPrefix(arg, "--host="))...)
		case arg == "--deny" && allowSelection:
			if i+1 >= len(args) {
				return f, errors.New("--deny 需要指定一个 SSH Host 别名")
			}
			i++
			f.denies = append(f.denies, splitCommaList(args[i])...)
		case strings.HasPrefix(arg, "--deny=") && allowSelection:
			f.denies = append(f.denies, splitCommaList(strings.TrimPrefix(arg, "--deny="))...)
		default:
			return f, fmt.Errorf("未知参数：%s", arg)
		}
	}
	return f, nil
}

func splitCommaList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// RunSSHBridgeCLI runs `cage ssh <status|enable|disable|sync>` using the default host SSH config.
func RunSSHBridgeCLI(ctx context.Context, configPath string, args []string, stdout, stderr io.Writer) int {
	return RunSSHBridgeCLIWithOptions(ctx, configPath, "", args, stdout, stderr)
}

// RunSSHBridgeCLIWithOptions runs `cage ssh` with an optional host SSH config path override (used in tests).
func RunSSHBridgeCLIWithOptions(ctx context.Context, configPath, hostConfigOverride string, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		_, _ = io.WriteString(stdout, sshBridgeCLIUsage)
		return 0
	}
	sub := args[0]
	rest := args[1:]
	if len(rest) > 0 && (rest[0] == "-h" || rest[0] == "--help") {
		_, _ = io.WriteString(stdout, sshBridgeCLIUsage)
		return 0
	}

	var allowSelection bool
	switch sub {
	case "status", "disable":
		allowSelection = false
	case "enable", "sync":
		allowSelection = true
	default:
		fmt.Fprintf(stderr, "未知子命令：%s\n%s", sub, sshBridgeCLIUsage)
		return 2
	}

	flags, err := parseSSHCLIFlags(rest, allowSelection)
	if err != nil {
		fmt.Fprintf(stderr, "参数错误：%v\n%s", err, sshBridgeCLIUsage)
		return 2
	}

	profile := filepath.Dir(configPath)

	// Build mutation payload when requested.
	var req sshBridgeMutationRequest
	if sub == "enable" {
		v := true
		req.Enabled = &v
	} else if sub == "disable" {
		v := false
		req.Enabled = &v
	}
	if flags.all {
		req.ApproveAll = true
	} else if flags.replace {
		hosts := flags.hosts
		if hosts == nil {
			hosts = []string{}
		}
		req.ApprovedAliases = &hosts
	} else if len(flags.hosts) > 0 {
		req.AddAliases = flags.hosts
	}
	if len(flags.denies) > 0 {
		req.RemoveAliases = flags.denies
	}

	// Prefer the running controller so live relay allowlists and guest SSH files update immediately.
	if hostConfigOverride == "" && !controllerLockFree(profile) {
		controller, err := connectHostCage(ctx, configPath, false)
		if err != nil {
			// If the controller retired between the lock probe and connect, fall back to offline mode.
			if !controllerLockFree(profile) {
				fmt.Fprintln(stderr, HostCLIDiagnostic(err.Error()))
				return 1
			}
		} else {
			defer controller.close()
			status, callErr := callSSHBridgeController(ctx, controller, sub, req)
			if callErr != nil {
				fmt.Fprintln(stderr, HostCLIDiagnostic(callErr.Error()))
				return 1
			}
			return renderSSHBridgeStatus(stdout, status, flags.jsonOut, true)
		}
	}

	// Offline fallback (controller not running): read/update ssh-bridge.json directly
	// using the shared sshbridge package so CLI and Workbench always enforce the same rules.
	hasMutation := req.Enabled != nil || req.ApproveAll || req.ApprovedAliases != nil || len(req.AddAliases) > 0 || len(req.RemoveAliases) > 0
	if hasMutation {
		current, err := sshbridge.LoadConfig(profile)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		hostCfg := hostConfigOverride
		if hostCfg == "" {
			hostCfg = sshbridge.DefaultHostConfigPath()
		}
		parsed, err := sshbridge.ParseHostConfig(hostCfg)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		next, err := sshbridge.ApplySelection(current, parsed, sshbridge.SelectionUpdate{
			Enabled:        req.Enabled,
			ApproveAll:     req.ApproveAll,
			ReplaceAliases: req.ApprovedAliases,
			AddAliases:     req.AddAliases,
			RemoveAliases:  req.RemoveAliases,
		})
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if err := sshbridge.SaveConfig(profile, next); err != nil {
			fmt.Fprintln(stderr, err)
			return 1
		}
		if next.Enabled {
			_, _ = sshbridge.EnsureKeysDir(profile)
		}
	}

	if sub == "sync" {
		fmt.Fprintln(stderr, "Cage 后台服务未运行，无法立即同步到 Sandbox VM。请先运行 cage start 启动环境后再执行 cage ssh sync。")
		return 1
	}

	status, _, err := sshbridge.Inspect(profile, hostConfigOverride)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	return renderSSHBridgeStatus(stdout, status, flags.jsonOut, false)
}

func callSSHBridgeController(ctx context.Context, controller *controllerClient, sub string, req sshBridgeMutationRequest) (sshbridge.Status, error) {
	invoke := func() (sshbridge.Status, error) {
		var status sshbridge.Status
		var err error
		switch sub {
		case "status":
			err = cliCall(ctx, controller, "GET", "/api/ssh-bridge", nil, &status)
		case "enable", "disable":
			err = cliCall(ctx, controller, "POST", "/api/ssh-bridge", req, &status)
		case "sync":
			err = cliCall(ctx, controller, "POST", "/api/ssh-bridge/sync", req, &status)
		}
		return status, err
	}

	status, err := invoke()
	var access *AgentError
	if errors.As(err, &access) && access.HTTPStatus == http.StatusLocked {
		if cliResumeTrusted(ctx, controller) {
			status, err = invoke()
		}
		access = nil
		if errors.As(err, &access) && access.HTTPStatus == http.StatusLocked {
			if hint, hintErr := cliWorkbenchAccessHint(ctx, controller); hintErr == nil && hint != "" {
				return status, errors.New(hint)
			}
		}
	}
	return status, err
}

func renderSSHBridgeStatus(w io.Writer, status sshbridge.Status, asJSON, controllerRunning bool) int {
	if asJSON {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		_ = enc.Encode(status)
		return 0
	}

	stateLabel := "已关闭"
	if status.Enabled {
		stateLabel = "已启用"
	}
	syncLabel := "未同步"
	if status.Synced {
		syncLabel = "已同步"
	} else if !controllerRunning {
		syncLabel = "未同步（环境未运行，启动后自动同步）"
	}
	relayLabel := "未运行"
	if status.RelayRunning {
		relayLabel = "运行中"
	}

	fmt.Fprintf(w, "Host SSH Bridge: %s\n", stateLabel)
	fmt.Fprintf(w, "同步状态: %s | 宿主机中继: %s\n", syncLabel, relayLabel)
	fmt.Fprintf(w, "宿主机 SSH 配置: %s\n", status.HostConfigPath)
	fmt.Fprintf(w, "专用私钥目录: %s\n", status.KeysDir)

	if len(status.Aliases) == 0 {
		fmt.Fprintln(w, "\n未在宿主机 SSH 配置中发现命名 Host 别名。")
	} else {
		fmt.Fprintf(w, "\n已发现 Host 别名 (%d 个，已勾选 %d 个):\n", len(status.Aliases), len(status.ApprovedAliases))
		for _, a := range status.Aliases {
			mark := "[ ]"
			if a.Approved {
				mark = "[x]"
			}
			extra := ""
			if a.User != "" {
				extra += " user=" + a.User
			}
			if a.ProxyJump != "" {
				extra += " jump=" + a.ProxyJump
			}
			if a.IsNew && !a.Approved {
				extra += " (新)"
			}
			fmt.Fprintf(w, "  %s %-20s -> %s:%d%s\n", mark, a.Name, a.HostName, a.Port, extra)
		}
	}

	if status.Enabled && len(status.ApprovedAliases) == 0 && len(status.Aliases) > 0 {
		fmt.Fprintln(w, "\n提示：尚未勾选任何 Host 别名。请运行 `cage ssh enable --host <别名>` 或 `cage ssh enable --all`。")
	}

	if len(status.Warnings) > 0 {
		fmt.Fprintln(w, "\n告警:")
		for _, warn := range status.Warnings {
			fmt.Fprintf(w, "  - [%s] %s\n", warn.Alias, warn.Message)
		}
	}

	if len(status.MissingKeys) > 0 {
		fmt.Fprintf(w, "\n缺失私钥（非阻塞，绝不自动复制宿主机 ~/.ssh 私钥）:\n")
		for _, mk := range status.MissingKeys {
			fmt.Fprintf(w, "  - [%s] %s -> 请手动放入 %s\n", mk.Alias, mk.KeyName, mk.ExpectedHostPath)
		}
		fmt.Fprintf(w, "目标目录提示：%s\n", status.KeysDir)
	}

	if status.LastError != "" {
		fmt.Fprintf(w, "\n最近错误: %s\n", status.LastError)
	}
	return 0
}
