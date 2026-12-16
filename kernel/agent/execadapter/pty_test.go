package execadapter

// PTY-исполнение (§4.3, §4.6): PTY включается только при наличии
// соответствующего мандата — отдельной операции shell.exec.pty; без явного
// разрешения PTY-запрос отклоняется fail-closed. Возможность «pty» заявлена
// только для сред, которые её реально поддерживают (capability negotiation).

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckPTYOperationRequiresExplicitPermission(t *testing.T) {
	// Обычный shell.exec не покрывает PTY (§4.3): понятный отказ fail-closed.
	plain := PolicyView{AllowedOperations: []string{OperationExec}}
	err := CheckPTYOperation(plain, "/srv/app")
	require.ErrorIs(t, err, ErrDenied)
	require.Contains(t, err.Error(), "shell.exec.pty")
	require.Contains(t, err.Error(), "policy denied")

	// Явное разрешение — проходит.
	granted := PolicyView{AllowedOperations: []string{OperationExec, OperationExecPTY}, AllowedPaths: []string{"/srv/app"}}
	require.NoError(t, CheckPTYOperation(granted, "/srv/app"))

	// Пустая политика — отказ без «льгот».
	require.ErrorIs(t, CheckPTYOperation(PolicyView{}, ""), ErrDenied)

	// Границы путей действуют и для PTY.
	bounded := PolicyView{AllowedOperations: []string{OperationExecPTY}, AllowedPaths: []string{"/srv/app"}}
	require.NoError(t, CheckPTYOperation(bounded, "/srv/app/run.sh"))
	require.ErrorIs(t, CheckPTYOperation(bounded, "/etc/shadow"), ErrDenied)
}

func TestSSHPTYDeniedWithoutMandatePermission(t *testing.T) {
	// Мандатная проверка PTY на адаптере: отказ звучит ДО обращения к
	// соединению (§4.5 — проверка до выполнения).
	adapter := NewSSHAdapter(SSHConfig{})
	plain := PolicyView{AllowedOperations: []string{OperationExec}}
	req := ExecRequest{Command: "top", PTY: &PTYRequest{}}

	_, err := adapter.Exec(context.Background(), plain, req)
	require.ErrorIs(t, err, ErrDenied)
	require.Contains(t, err.Error(), "shell.exec.pty")

	_, err = adapter.StreamExec(context.Background(), plain, req, func(string) {})
	require.ErrorIs(t, err, ErrDenied)

	// С разрешением — доходит до проверки соединения.
	granted := PolicyView{AllowedOperations: []string{OperationExec, OperationExecPTY}}
	_, err = adapter.Exec(context.Background(), granted, req)
	require.ErrorIs(t, err, ErrNotConnected)

	// Без PTY прежняя операция shell.exec работает как раньше.
	_, err = adapter.Exec(context.Background(), plain, ExecRequest{Command: "ls"})
	require.ErrorIs(t, err, ErrNotConnected)

	// Неверные размеры терминала — ошибка формы, а не молчаливое подставление.
	_, err = adapter.Exec(context.Background(), granted, ExecRequest{
		Command: "top", PTY: &PTYRequest{Cols: -5},
	})
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrDenied)
}

func TestPTYRequestDefaults(t *testing.T) {
	var nilReq *PTYRequest
	require.NoError(t, nilReq.validate())
	require.Equal(t, defaultPTYTerm, nilReq.term())
	require.Equal(t, defaultPTYCols, nilReq.cols())
	require.Equal(t, defaultPTYRows, nilReq.rows())

	custom := &PTYRequest{Term: "xterm-256color", Cols: 132, Rows: 43}
	require.NoError(t, custom.validate())
	require.Equal(t, "xterm-256color", custom.term())
	cols, rows := custom.Size()
	require.Equal(t, 132, cols)
	require.Equal(t, 43, rows)

	require.Error(t, (&PTYRequest{Rows: 5000}).validate())
	require.Error(t, (&PTYRequest{Term: "bad\nterm"}).validate())
}

func TestSSHExecPTYStreamsMergedOutput(t *testing.T) {
	// Фейковый PTY-вывод end-to-end (ин-процесс SSH-сервер, §4.3): запрос PTY
	// доходит до сервера с размерами терминала, вывод потоковый и объединённый
	// (stderr в канале PTY не разделяется).
	server := startTestSSHServer(t)
	adapter := connectTestSSH(t, server, nil)

	var chunks []string
	policy := PolicyView{AllowedOperations: []string{OperationExec, OperationExecPTY}, AllowedPaths: []string{"/"}}
	result, err := adapter.StreamExec(context.Background(), policy, ExecRequest{
		Command: "echo out; echo err >&2",
		Cwd:     "/",
		PTY:     &PTYRequest{Cols: 100, Rows: 30},
	}, func(chunk string) { chunks = append(chunks, chunk) })
	require.NoError(t, err)
	require.True(t, result.PTY, "результат помечен как PTY")
	require.Contains(t, result.Stdout, "out")
	require.Contains(t, result.Stdout, "err", "вывод PTY объединён в один поток")
	require.Empty(t, result.Stderr, "разделение потоков при PTY недоступно")
	require.Equal(t, 0, result.ExitCode)

	// Чанки живого вывода ушли в sink (§8.4), а не только в итоговый буфер.
	require.NotEmpty(t, chunks)
	require.Contains(t, strings.Join(chunks, ""), "out")

	// Сервер получил pty-req с размерами и типом терминала.
	got := server.pty()
	require.True(t, got.accepted)
	require.Equal(t, "xterm", got.term)
	require.Equal(t, 100, got.cols)
	require.Equal(t, 30, got.rows)

	// Код выхода при PTY сохраняется.
	result, err = adapter.Exec(context.Background(), policy, ExecRequest{
		Command: "exit 3", PTY: &PTYRequest{},
	})
	require.NoError(t, err)
	require.Equal(t, 3, result.ExitCode)
	require.True(t, result.PTY)

	// Размеры по умолчанию — 80×24.
	_, err = adapter.Exec(context.Background(), policy, ExecRequest{Command: "true", PTY: &PTYRequest{}})
	require.NoError(t, err)
	got = server.pty()
	require.Equal(t, defaultPTYCols, got.cols)
	require.Equal(t, defaultPTYRows, got.rows)
}
