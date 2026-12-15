package workbench

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Lee-xeo/Claude-Cage/internal/cage"
	"github.com/Lee-xeo/Claude-Cage/internal/paths"
	"github.com/Lee-xeo/Claude-Cage/internal/tooladapter"
)

// A process holds additional mounts until it exits, including a detached PTY.
// The current project itself is an ordinary persistent workbench project.
type hostCLIUse struct {
	account     string
	profile     string
	changesAuth bool
	workspace   string
	folders     []string
	extra       []string
	cancel      context.CancelFunc
}

func nativeCLIProfile(account claudeSelection) string {
	if account.GuestID != "" {
		return account.GuestID
	}
	return "default"
}

func (s *Server) checkCLIAccountUse(account claudeSelection, changing bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for use := range s.hostCLIUses {
		if use.profile == nativeCLIProfile(account) && (changing || use.changesAuth) {
			return errors.New("该账号的 CLI 任务与登录变更不能同时执行，请在当前任务结束后重试")
		}
	}
	return nil
}

// Caller holds the environment operation lock. A lock during a mount must
// not turn into a persisted directory grant after the user has locked Cage.
func (s *Server) shareCLIProject(ctx context.Context, dir string) error {
	s.mu.Lock()
	previous := s.projectShares[dir]
	s.mu.Unlock()
	if err := s.ensureProjectShare(dir); err != nil {
		return err
	}
	s.account.mu.Lock()
	err := errMobileLocked
	if s.mobileAuthorized(ctx) {
		err = s.rememberSharedProject(dir)
	}
	s.account.mu.Unlock()
	if err != nil && previous == nil {
		s.detachProjectFolders([]string{dir})
	}
	return err
}

func (s *Server) registerCLIUse(use *hostCLIUse) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hostCLIUses == nil {
		s.hostCLIUses = make(map[*hostCLIUse]bool)
	}
	s.hostCLIUses[use] = true
}

// Caller holds op. A temporary mount may have been made persistent, or acquired
// by another process, after this command started.
func (s *Server) releaseCLIUse(use *hostCLIUse) {
	s.mu.Lock()
	delete(s.hostCLIUses, use)
	var unused []string
	for _, path := range use.extra {
		used := false
		for other := range s.hostCLIUses {
			if slices.Contains(other.extra, path) {
				used = true
				break
			}
		}
		if !used {
			unused = append(unused, path)
		}
	}
	s.mu.Unlock()
	if len(unused) == 0 {
		return
	}
	grants, err := s.projectPaths()
	if err != nil {
		return
	}
	s.detachProjectFolders(slices.DeleteFunc(unused, func(p string) bool { return slices.Contains(grants, p) }))
}

func (s *Server) releaseCLIProcess(use *hostCLIUse) {
	s.op.Lock()
	defer s.op.Unlock()
	s.releaseCLIUse(use)
}

func (s *Server) cliExtraDir(value, cwd string, use *hostCLIUse) (string, error) {
	if value == "" {
		return value, nil
	}
	hostDir := value
	if !filepath.IsAbs(hostDir) {
		if strings.HasPrefix(value, "/") {
			return value, nil
		}
		hostDir = filepath.Join(cwd, value)
	}
	resolved, err := paths.Resolve(hostDir)
	if os.IsNotExist(err) {
		return value, nil
	} // It may be a guest-only path.
	if err != nil {
		return "", err
	}
	if _, err = os.Stat(resolved); os.IsNotExist(err) {
		return value, nil
	} else if err != nil {
		return "", err
	}
	resolved, err = validateWorkspace(resolved, s.profile)
	if err != nil {
		return "", err
	}
	for _, root := range append(slices.Clone(use.folders), use.extra...) {
		if cage.StorageContains(root, resolved) {
			return guestPath(resolved), nil
		}
	}
	grants, err := s.projectPaths()
	if err != nil {
		return "", err
	}
	root, _ := sharedRoot(runProjects{Projects: grants}, resolved)
	if root != "" {
		if err := s.ensureProjectShare(root); err != nil {
			return "", err
		}
		use.folders = append(use.folders, root)
	} else {
		if err := s.ensureProjectShare(resolved); err != nil {
			return "", err
		}
		use.extra = append(use.extra, resolved)
	}
	return guestPath(resolved), nil
}

func cliInfo(args []string) bool {
	return claudeToolAdapter().AnalyzeCLIArgs(args).IsInfoOnly
}

func cliGlobal(args []string) bool {
	return claudeToolAdapter().AnalyzeCLIArgs(args).IsGlobal
}

func cliSubcommand(args []string) bool {
	return claudeToolAdapter().AnalyzeCLIArgs(args).IsSubcommand
}

// Identify the command and its verb without treating a prompt or an option's
// operand as an account mutation. The original argv still reaches the guest CLI.
func cliWords(args []string) (string, string) {
	a := claudeToolAdapter().AnalyzeCLIArgs(args)
	return a.Command, a.Verb
}

func cliOption(args []string, names ...string) (string, bool) {
	return claudeToolAdapter().AnalyzeCLIArgs(args).Option(names...)
}

func (s *Server) cliArguments(args []string, dir string, use *hostCLIUse) ([]string, error) {
	return s.cliArgumentsForTool(claudeToolAdapter(), args, dir, use)
}

func (s *Server) cliArgumentsForTool(adapter tooladapter.ToolAdapter, args []string, dir string, use *hostCLIUse) ([]string, error) {
	analysis := adapter.AnalyzeCLIArgs(args)
	out := slices.Clone(analysis.PassThroughArgs)
	for _, opt := range analysis.ExtraDirs {
		if opt.ValueIndex < 0 {
			continue
		}
		path, err := s.cliExtraDir(opt.Value, dir, use)
		if err != nil {
			return nil, err
		}
		if opt.Inline {
			out[opt.ValueIndex] = opt.Flag + "=" + path
		} else {
			out[opt.ValueIndex] = path
		}
	}
	// Resolve paths after all explicit grants, including --add-dir appearing
	// later in argv. Inline JSON and guest-relative paths retain their meaning.
	roots := append(slices.Clone(use.folders), use.extra...)
	for _, option := range analysis.HostPaths {
		if option.ValueIndex < 0 || !filepath.IsAbs(option.Value) {
			continue
		}
		resolved, err := paths.Resolve(option.Value)
		if err != nil {
			continue
		}
		for _, root := range roots {
			if cage.StorageContains(root, resolved) {
				out[option.ValueIndex] = guestPath(resolved)
				if option.Inline {
					out[option.ValueIndex] = option.Flag + "=" + out[option.ValueIndex]
				}
				break
			}
		}
	}
	if analysis.IsSubcommand || analysis.IsGlobal || analysis.Bare {
		return out, nil
	}
	extraDirFlag := adapter.CLIInvocation().ExtraDirFlag
	if extraDirFlag == "" {
		return out, nil
	}
	var additional []string
	folders, err := s.projectFolders(use.workspace)
	if err != nil {
		return nil, err
	}
	for _, folder := range folders {
		if !cage.StorageContains(folder, dir) {
			additional = append(additional, extraDirFlag+"="+guestPath(folder))
		}
	}
	return slices.Insert(out, analysis.StopIndex, additional...), nil
}

// The common guest MCP connection does not identify a particular PTY. A
// project-bound tool may run only if every possible CLI caller shares that
// folder. Explicit calls from the installed plugin's own view remain separate.
func (s *Server) checkCLIHostProject(dir string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for use := range s.hostCLIUses {
		if (use.workspace != "" || use.profile != "") && !slices.Contains(use.folders, dir) && !slices.Contains(use.extra, dir) {
			return errors.New("多个终端使用不同项目，无法确认此工具的目标目录。请在对应项目中执行。")
		}
	}
	return nil
}

// PTYs are counted by terminalManager. A pipe has no visible tab, but still
// holds its account during scheduling, removal and reauthorization.
func (s *Server) activeAccountRuns() map[string]int {
	active := s.mobileCLI.activeAccounts()
	s.mu.Lock()
	defer s.mu.Unlock()
	for use := range s.hostCLIUses {
		if use.cancel != nil && use.account != "" {
			active[use.account]++
		}
	}
	return active
}
