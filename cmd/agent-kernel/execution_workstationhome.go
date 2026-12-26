package main

// Домашние пути workstation (§4.2): агент видит машину по карточке среды
// (execution.targets.inspect → host_user/host_home) и может передавать пути
// с ведущей тильдой — ядро раскрывает её детерминированно до авторизации и
// диспетчеризации. Модель не выдумывает $HOME: инцидент 2026-12-26 — задание
// «изучить ~/Projects/hh» модель раскрыла в несуществующего пользователя
// (/Users/vladsudovitsky/...), потому что реальный home в её контексте не
// встречался.

import (
	"context"
	"errors"
	"strings"

	"github.com/temporality-project/temporality/kernel/agent"
	"github.com/temporality-project/temporality/workspace"
)

// isWorkstationHomeTarget — workstation-цель, чьи пути ядро раскрывает:
// desktop-connector (§4.2). Windows-адаптер (§4.4) и SSH (§4.3) не входят:
// там тильду раскрывает PowerShell/удалённый shell, повторное раскрытие
// сломало бы сверку и исполнение.
func isWorkstationHomeTarget(target workspace.ExecutionTarget) bool {
	return isWorkstationTarget(target) && !execWindowsIsTarget(target)
}

// expandWorkstationHomePath — ведущая ~ или ~/… раскрывается в home цели.
// «~user/…» (чужой home) не трогается — литеральный путь честно отклонится
// на исполнителе. При неизвестном home раскрытие невозможно — явный отказ,
// а не выдуманный путь (fail-closed).
func expandWorkstationHomePath(raw, home string) (string, error) {
	path := strings.TrimSpace(raw)
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return raw, nil
	}
	if home == "" {
		return "", errors.New("target home directory is unknown: pass an absolute path (host_home in execution.targets.inspect)")
	}
	home = strings.TrimRight(home, "/\\")
	if path == "~" {
		return home, nil
	}
	suffix := strings.TrimPrefix(path, "~/")
	if strings.Contains(home, "\\") {
		// Windows-home: разделитель раскрытого пути — как в самом home,
		// иначе путь не совпадёт с allowed_paths, записанными по карточке.
		return home + "\\" + strings.ReplaceAll(suffix, "/", "\\"), nil
	}
	return home + "/" + suffix, nil
}

// expandWorkstationFormPaths — раскрытие ~ в путях формы операции (§6.2):
// до авторизации (мандатная сверка идёт по фактическому абсолютному пути)
// и до диспетчеризации (исполнитель получает уже раскрытый путь). Только
// workstation desktop-connector: Windows/SSH раскрывают тильду сами (§4.3,
// §4.4), native-цель — sandbox с собственной домашней средой.
func expandWorkstationFormPaths(form agent.ExecutionCall, target workspace.ExecutionTarget) (agent.ExecutionCall, error) {
	if !isWorkstationHomeTarget(target) {
		return form, nil
	}
	if form.Path == "" && form.Cwd == "" {
		return form, nil
	}
	var err error
	if form.Path, err = expandWorkstationHomePath(form.Path, target.HostHome); err != nil {
		return form, err
	}
	if form.Cwd, err = expandWorkstationHomePath(form.Cwd, target.HostHome); err != nil {
		return form, err
	}
	return form, nil
}

// execWorkstationMandateViewOf — вид мандатов для workstation (§6.2): пути
// allowed_paths/denied_paths с ведущей ~~/~/‹› раскрываются в home цели той же
// функцией, что и путь операции. Повторяет приём Windows-свёртки
// (execution_windowsadapter.go): нормализация обеих сторон сравнения не
// расширяет полномочия. nil — legacy-режим без контура мандатов.
func execWorkstationMandateViewOf(store executionMandateStore, home string) executionMandateStore {
	if store == nil || home == "" {
		return store
	}
	return execWorkstationMandateView{inner: store, home: home}
}

type execWorkstationMandateView struct {
	inner executionMandateStore
	home  string
}

var _ executionMandateStore = execWorkstationMandateView{}

func (v execWorkstationMandateView) CreateMandate(ctx context.Context, m *workspace.Mandate) error {
	return v.inner.CreateMandate(ctx, m)
}

func (v execWorkstationMandateView) GetMandate(ctx context.Context, id string) (workspace.Mandate, error) {
	mandate, err := v.inner.GetMandate(ctx, id)
	if err != nil {
		return mandate, err
	}
	return expandWorkstationMandatePaths(mandate, v.home), nil
}

func (v execWorkstationMandateView) ListMandates(ctx context.Context, userID string, activeOnly bool) ([]workspace.Mandate, error) {
	mandates, err := v.inner.ListMandates(ctx, userID, activeOnly)
	if err != nil {
		return nil, err
	}
	out := make([]workspace.Mandate, 0, len(mandates))
	for _, mandate := range mandates {
		out = append(out, expandWorkstationMandatePaths(mandate, v.home))
	}
	return out, nil
}

// expandWorkstationMandatePaths — копия мандата с раскрытыми ~-путями
// ограничений. Карта лимитов копируется: хранимые значения не мутируются.
// Пути с чужой ~user остаются литеральными (раскрытие их не трогает).
func expandWorkstationMandatePaths(mandate workspace.Mandate, home string) workspace.Mandate {
	limits := make(map[string]any, len(mandate.Limits))
	for key, value := range mandate.Limits {
		limits[key] = value
	}
	for _, key := range []string{"allowed_paths", "denied_paths"} {
		paths := executionStringList(limits[key])
		if len(paths) == 0 {
			continue
		}
		list := make([]any, 0, len(paths))
		for _, item := range paths {
			// home известен (обёртка вешается только с ним) — ошибка
			// раскрытия здесь невозможна; путь остаётся как есть.
			expanded, _ := expandWorkstationHomePath(item, home)
			list = append(list, expanded)
		}
		limits[key] = list
	}
	mandate.Limits = limits
	return mandate
}
