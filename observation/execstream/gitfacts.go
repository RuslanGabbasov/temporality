package execstream

import (
	"regexp"
	"strings"
	"time"
)

// Детекция git-команд на границах исполнения (docs/uee-execution-control-fixes.md
// §6.4): структурированные git.* события поверх фактически наблюдаемых
// команд и их вывода. Git Events — другой уровень наблюдения, чем file.*:
// git-команда не подменяет файловые изменения и наоборот.
//
// Достоверность (§6.6): аргументы команды видны всегда → факты из них
// помечаются inferred_fields; вывод команды (когда записан) подтверждает
// branch/SHA/конфликты. Нет данных — поле остаётся пустым, ничего не
// выдумывается.

// GitFact — структурированный факт git-операции (§6.4).
type GitFact struct {
	// Repository — рабочий каталог команды (путь к репозиторию, если известен).
	Repository string
	// Subcommand — подкоманда git (status|diff|commit|checkout|push|pull|merge|...).
	Subcommand string
	// Branch — ветка, если выводится из аргументов/вывода.
	Branch string
	// CommitSHA — SHA коммита, если известен.
	CommitSHA string
	// Author — автор операции (из вывода git commit), если известен.
	Author string
	// Files — затронутые файлы, если видны в выводе.
	Files []string
	// Result — success|failed|conflict.
	Result string
	// EventType — тип события словаря §4.4 для этой операции.
	EventType string
	// Inferred — поля, выведенные из аргументов (не подтверждённые выводом).
	Inferred []string
	// Command — замаскированная строка команды.
	Command string
	// ExitCode — код выхода команды, если известен.
	ExitCode *int
	// DiffRef/DiffStored — ссылка на diff и честный признак хранения (§6.2).
	DiffRef    string
	DiffStored bool
}

// gitSubcommandAlias — написания подкоманд → канон.
var gitSubcommandAlias = map[string]string{
	"co": "checkout", "ci": "commit", "br": "branch", "st": "status",
	"diff": "diff", "show": "diff", "fetch": "fetch", "rebase": "rebase",
}

// gitBranchFlagPrefixes — флаги, следом за которым идёт имя ветки.
var gitBranchFlagPrefixes = []string{"-b", "-B", "-c", "--branch", "--set-upstream-to"}

// DetectGitCommand разбирает команду: возвращает git-факт (по маскированной
// строке — содержимое не хранится) и false, если команда не git.
// Branch/Files/… из аргументов помечаются как inferred (§6.6).
func DetectGitCommand(command, workingDir string) (GitFact, bool) {
	masked := MaskCommand(command)
	tokens := tokenizeCommand(masked)
	for len(tokens) > 0 && (tokens[0] == "sudo" || tokens[0] == "env") {
		tokens = tokens[1:]
	}
	for len(tokens) > 0 && strings.Contains(tokens[0], "=") && !strings.HasPrefix(tokens[0], "-") {
		tokens = tokens[1:] // присвоения окружения перед git
	}
	if len(tokens) == 0 {
		return GitFact{}, false
	}
	if BaseName(tokens[0]) != "git" {
		return GitFact{}, false
	}
	tokens = tokens[1:]
	subcommand := ""
	for _, token := range tokens {
		if strings.HasPrefix(token, "-") {
			continue // глобальные опции git (-C path, --no-pager, ...)
		}
		subcommand = token
		break
	}
	if subcommand == "" {
		return GitFact{}, false
	}
	canonical := subcommand
	if alias, ok := gitSubcommandAlias[subcommand]; ok {
		canonical = alias
	}
	fact := GitFact{
		Repository: workingDir,
		Subcommand: canonical,
		Command:    masked,
		Result:     "success",
	}
	rest := tokensAfter(tokens, subcommand)
	switch canonical {
	case "status":
		fact.EventType = TypeGitStatus
	case "diff":
		fact.EventType = TypeGitDiff
	case "commit":
		fact.EventType = TypeGitCommitCreated
		if branch := gitBranchFromCommitArgs(rest); branch != "" {
			fact.Branch = branch
			fact.Inferred = append(fact.Inferred, "branch")
		}
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			if match := gitAuthorFlagPattern.FindStringSubmatch(arg); match != nil {
				fact.Author = strings.Trim(match[1], `"'`)
				fact.Inferred = append(fact.Inferred, "author")
				continue
			}
			if strings.EqualFold(arg, "--author") && i+1 < len(rest) {
				fact.Author = strings.Trim(rest[i+1], `"'`)
				fact.Inferred = append(fact.Inferred, "author")
				i++
			}
		}
	case "push":
		fact.EventType = TypeGitPush
		if branch := gitBranchFromRefArgs(rest); branch != "" {
			fact.Branch = branch
			fact.Inferred = append(fact.Inferred, "branch")
		}
	case "pull":
		fact.EventType = TypeGitPull
		if branch := gitBranchFromRefArgs(rest); branch != "" {
			fact.Branch = branch
			fact.Inferred = append(fact.Inferred, "branch")
		}
	case "merge":
		fact.EventType = TypeGitMerge
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			fact.Branch = strings.TrimPrefix(rest[0], "origin/")
			fact.Inferred = append(fact.Inferred, "branch")
		}
	case "checkout", "switch":
		if branch, created := gitCheckoutTarget(rest); branch != "" {
			fact.Branch = branch
			fact.Inferred = append(fact.Inferred, "branch")
			if created {
				fact.EventType = TypeGitBranchCreated
			} else {
				fact.EventType = TypeGitCheckout
			}
		} else {
			fact.EventType = TypeGitCheckout
		}
	case "branch":
		if branch, changed := gitBranchSubcommand(rest); branch != "" {
			fact.Branch = branch
			fact.Inferred = append(fact.Inferred, "branch")
			if changed {
				fact.EventType = TypeGitBranchChanged
			} else {
				fact.EventType = TypeGitBranchCreated
			}
		} else {
			fact.EventType = TypeGitStatus
		}
	default:
		// Неизвестная git-команда не получает выдуманного типа события:
		// фиксируется только при ошибке (git.operation_failed).
		fact.EventType = ""
	}
	return fact, true
}

func tokensAfter(tokens []string, token string) []string {
	for i, t := range tokens {
		if t == token {
			return tokens[i+1:]
		}
	}
	return nil
}

// gitCheckoutTarget — цель checkout/switch: имя ветки/путевика и признак
// создания новой ветки (-b/-c/--create).
func gitCheckoutTarget(args []string) (string, bool) {
	created := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-b" || arg == "-B" || arg == "--create" || arg == "-c" || arg == "-C":
			created = true
			if i+1 < len(args) {
				return strings.TrimPrefix(args[i+1], "origin/"), created
			}
		case strings.HasPrefix(arg, "--create="):
			return strings.TrimPrefix(arg, "--create="), true
		case strings.HasPrefix(arg, "-"):
			// прочие флаги
		default:
			return strings.TrimPrefix(arg, "origin/"), created
		}
	}
	return "", created
}

// gitBranchSubcommand — цель git branch: создание/переименование/удаление.
func gitBranchSubcommand(args []string) (string, bool) {
	changed := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-m" || arg == "-M" || arg == "-d" || arg == "-D" || arg == "--delete" || arg == "--move":
			changed = true
		case strings.HasPrefix(arg, "-"):
		default:
			return arg, changed
		}
	}
	return "", changed
}

// gitBranchFromCommitArgs — ветка коммита из аргументов не выводится
// (головная ветка неизвестна без вывода) — возвращаем пусто.
func gitBranchFromCommitArgs(args []string) string {
	for i := 0; i < len(args); i++ {
		if args[i] == "--branch" && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

// gitBranchFromRefArgs — ветка push/pull: при двух позиционных аргументах
// первый — remote, второй — refspec; при одном — refspec (ветка).
func gitBranchFromRefArgs(args []string) string {
	positional := []string{}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		ref := arg
		if idx := strings.Index(ref, ":"); idx > 0 {
			ref = ref[:idx]
		}
		positional = append(positional, ref)
	}
	branch := ""
	switch {
	case len(positional) >= 2:
		branch = positional[1]
	case len(positional) == 1:
		branch = positional[0]
	}
	return strings.TrimPrefix(branch, "origin/")
}

// Паттерны вывода git (§6.4): SHA коммита, конфликты, изменённые файлы.
var (
	gitCommitSHAPattern  = regexp.MustCompile(`\[(?:[^\]]*\s)?([0-9a-f]{7,40})\]`)
	gitAuthorFlagPattern = regexp.MustCompile(`(?i)^--author[= ](.+)$`)
	gitConflictPattern   = regexp.MustCompile(`(?i)CONFLICT \(|Merge conflict|Unmerged paths|fix conflicts`)
	gitFileListPattern   = regexp.MustCompile(`(?m)^\s*(?:modified|deleted|new file|renamed|both added|both modified):\s+(.+)$`)
	gitBranchLinePattern = regexp.MustCompile(`(?m)^(?:On branch|Your branch is on|HEAD detached at|Switched to (?:a new )?branch )\s*'?([^\s']+)`)
)

// GitFactFromOutput дополняет факт данными записанного вывода команды (§6.6:
// вывод подтверждает branch/SHA/конфликты; без вывода поля остаются пустыми).
func GitFactFromOutput(fact GitFact, output string, exitCode *int) GitFact {
	fact.ExitCode = exitCode
	if output != "" {
		if match := gitCommitSHAPattern.FindStringSubmatch(output); match != nil {
			fact.CommitSHA = match[1]
			fact.Inferred = withoutString(fact.Inferred, "commit_sha")
		}
		if match := gitBranchLinePattern.FindStringSubmatch(output); match != nil {
			fact.Branch = strings.TrimSuffix(match[1], ".")
			fact.Inferred = withoutString(fact.Inferred, "branch")
		}
		if matches := gitFileListPattern.FindStringSubmatch(output); matches != nil {
			fact.Files = append(fact.Files, strings.TrimSpace(matches[1]))
		}
	}
	if gitConflictPattern.MatchString(output) {
		fact.Result = "conflict"
		fact.EventType = TypeGitConflict
		return fact
	}
	if exitCode != nil && *exitCode != 0 {
		fact.Result = "failed"
		if fact.EventType == "" {
			fact.EventType = TypeGitOperationFailed
		}
	}
	return fact
}

func withoutString(list []string, value string) []string {
	out := list[:0]
	for _, item := range list {
		if item != value {
			out = append(out, item)
		}
	}
	return out
}

// GitEvent — событие git.* из факта (§6.4). nil — операция без зафиксированного
// события (неизвестная подкоманда без ошибки): наблюдение не выдумывает тип.
func GitEvent(at time.Time, ctx FactContext, fact GitFact) *ExecutionEvent {
	return gitEventFor(fact.EventType, at, ctx, fact)
}

func gitEventFor(eventType string, at time.Time, ctx FactContext, fact GitFact) *ExecutionEvent {
	if eventType == "" {
		if fact.Result == "failed" {
			eventType = TypeGitOperationFailed
		} else {
			return nil
		}
	}
	payload := map[string]any{
		"git_command": fact.Subcommand,
		"result":      fact.Result,
	}
	if fact.Repository != "" {
		payload["repository"] = fact.Repository
	}
	if fact.Branch != "" {
		payload["branch"] = fact.Branch
	}
	if fact.CommitSHA != "" {
		payload["commit_sha"] = fact.CommitSHA
	}
	if fact.Author != "" {
		payload["author"] = fact.Author
	}
	if len(fact.Files) > 0 {
		payload["files"] = fact.Files
	}
	if fact.ExitCode != nil {
		payload["exit_code"] = *fact.ExitCode
	}
	if len(fact.Inferred) > 0 {
		payload["inferred_fields"] = fact.Inferred
	}
	if fact.Command != "" {
		payload["command"] = fact.Command
	}
	diffRef := fact.DiffRef
	if diffRef == "" && ctx.OperationID != "" {
		diffRef = "operation://" + ctx.OperationID
	}
	if diffRef != "" {
		payload["diff_ref"] = diffRef
		payload["diff_stored"] = fact.DiffStored
	}
	entity := fact.Repository
	if entity == "" {
		entity = ctx.OperationID
	}
	targets := []map[string]any{{
		"type":      TargetRepository,
		"id":        gitRepositoryID(fact, ctx),
		"operation": gitTargetOperation(eventType),
		"status":    gitTargetStatus(fact.Result),
	}}
	payload["targets"] = targets
	event := factEvent(eventType, at, ctx, entity, payload)
	if diffRef != "" {
		event.EvidenceRefs = append(event.EvidenceRefs, EvidenceRef{Ref: diffRef, Type: "diff"})
	}
	return &event
}

func gitRepositoryID(fact GitFact, ctx FactContext) string {
	if fact.Repository != "" {
		return fact.Repository
	}
	if ctx.WorkspaceID != "" {
		return ctx.WorkspaceID
	}
	return ctx.TargetID
}

func gitTargetOperation(eventType string) string {
	switch eventType {
	case TypeGitCommitCreated:
		return OpCreate
	case TypeGitStatus, TypeGitDiff:
		return OpRead
	case TypeGitConflict, TypeGitOperationFailed:
		return OpUpdate
	default:
		return OpUpdate
	}
}

func gitTargetStatus(result string) string {
	switch result {
	case "failed", "conflict":
		return StatusFailed
	case "success":
		return StatusCompleted
	default:
		return StatusRunning
	}
}

// GitEvents — события git.* границы исполнения git-команды (§6.4):
// merge/pull с конфликтом даёт и событие самой операции, и git.conflict —
// это разные факты. process.* эмитит вызывающая граница.
func GitEvents(at time.Time, ctx FactContext, fact GitFact) []ExecutionEvent {
	var events []ExecutionEvent
	if event := GitEvent(at, ctx, fact); event != nil {
		events = append(events, *event)
	}
	if fact.Result == "conflict" && fact.EventType == TypeGitConflict {
		// Операция (merge/pull/...) зафиксирована отдельно от конфликта.
		switch fact.Subcommand {
		case "merge", "pull", "rebase", "cherry-pick":
			operationType := map[string]string{
				"merge": TypeGitMerge, "pull": TypeGitPull,
			}[fact.Subcommand]
			if operationType != "" {
				operation := fact
				operation.EventType = operationType
				operation.Result = "conflict"
				if event := gitEventFor(operationType, at, ctx, operation); event != nil {
					events = append(events, *event)
				}
			}
		}
	}
	return events
}
