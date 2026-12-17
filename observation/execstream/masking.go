package execstream

import (
	"regexp"
	"strings"

	"github.com/temporality-project/temporality/observation"
)

// Маскирование чувствительных значений в командах и аргументах (§6.3):
// аргументы процессных событий фиксируются, но значения секретов в них
// заменяются маркером. Две линии защиты: собственные формы ключей
// (password/token/secret/… в --key=value, key=value, --key value) плюс
// детерминированные паттерны секретов observation.RedactString.
// Маскирование идемпотентно: повторная обработка ничего не меняет.

// sensitiveAssignPattern — присвоение значения чувствительному ключу в
// аргументе: key=value, --key=value, --key value (значение второго токена
// маскирует следующий токен в MaskArgs).
var sensitiveAssignPattern = regexp.MustCompile(
	`(?i)^(--?|/)?(pass(word|phrase)?|pwd|token|secret|api[_-]?key|access[_-]?key|auth|credential|private[_-]?key)(=)(.*)$`)

// sensitiveFlagPattern — флаг с отдельным значением (--password hunter2).
var sensitiveFlagPattern = regexp.MustCompile(
	`(?i)^(--?|/)(pass(word|phrase)?|pwd|token|secret|api[_-]?key|access[_-]?key|auth|credential|private[_-]?key)$`)

const redactedValue = "<redacted>"

// MaskArg маскирует один аргумент команды; secondValue — признак того, что
// аргумент является значением чувствительного флага (следующий токен).
func MaskArg(arg string) string {
	if sensitiveAssignPattern.MatchString(arg) {
		parts := strings.SplitN(arg, "=", 2)
		return parts[0] + "=" + redactedValue
	}
	if sensitiveFlagPattern.MatchString(arg) {
		return arg
	}
	return observation.RedactString(arg)
}

// MaskArgs маскирует список аргументов: значение после чувствительного флага
// заменяется целиком.
func MaskArgs(args []string) []string {
	if len(args) == 0 {
		return nil
	}
	out := make([]string, 0, len(args))
	redactNext := false
	for _, arg := range args {
		if redactNext {
			out = append(out, redactedValue)
			redactNext = false
			continue
		}
		if sensitiveFlagPattern.MatchString(arg) {
			out = append(out, arg)
			redactNext = true
			continue
		}
		out = append(out, MaskArg(arg))
	}
	return out
}

// RedactError — причина ошибки без чувствительных значений (§6.3, §9.1).
func RedactError(err error) string {
	if err == nil {
		return ""
	}
	return MaskCommand(err.Error())
}

// MaskCommand маскирует строку команды (§6.3): значения чувствительных
// присвоений (включая «--key value» через пробел) и известные формы секретов.
func MaskCommand(command string) string {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return ""
	}
	tokens := tokenizeCommand(trimmed)
	masked := MaskArgs(tokens)
	joined := strings.Join(masked, " ")
	// Скобки/кавычки токенизатор сохраняет как есть; финальная линия защиты —
	// паттерны секретов поверх всей строки.
	return observation.RedactString(joined)
}

// MaskExecParts разбирает команду на (executable, maskedArgs, maskedCommand).
func MaskExecParts(command string) (string, []string, string) {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return "", nil, ""
	}
	tokens := tokenizeCommand(trimmed)
	if len(tokens) == 0 {
		return "", nil, observation.RedactString(trimmed)
	}
	masked := MaskArgs(tokens)
	executable := masked[0]
	return executable, masked[1:], strings.Join(masked, " ")
}

// tokenizeCommand — грубая токенизация команды с поддержкой кавычек: нужна
// для маскирования и git-разбора, а не для исполнения — экзотические
// конструкции шелла сохраняются в исходном виде внутри токена.
func tokenizeCommand(command string) []string {
	var tokens []string
	var current strings.Builder
	inSingle, inDouble := false, false
	flush := func() {
		if current.Len() > 0 {
			tokens = append(tokens, current.String())
			current.Reset()
		}
	}
	for _, r := range command {
		switch {
		case r == '\'' && !inDouble:
			inSingle = !inSingle
			current.WriteRune(r)
		case r == '"' && !inSingle:
			inDouble = !inDouble
			current.WriteRune(r)
		case (r == ' ' || r == '\t' || r == '\n') && !inSingle && !inDouble:
			flush()
		default:
			current.WriteRune(r)
		}
	}
	flush()
	return tokens
}
