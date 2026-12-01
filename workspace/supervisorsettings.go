package workspace

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Supervisor settings (docs/supervisor-model.md): the installation-wide
// configuration of the model that works FOR the administrator rather than on
// tasks — judging evaluations, monitoring harness problems, and (planned)
// triage of failures and user friction. Stored in the workspace_setting KV;
// every value is validated on write and has a sane default on read, so a
// broken row degrades to defaults instead of breaking runs.
const (
	// SettingSupervisorVisionModel: the model used for image-bearing calls when
	// the run's main model is not multimodal. Empty = images go to the main
	// model as before.
	SettingSupervisorVisionModel = "supervisor.vision.model"
	// Human attention estimation coefficients (docs/supervisor-model.md §5):
	// Human Attention Spend is an ESTIMATE of the time a human spends reading
	// conclusions and writing answers — not the wall-clock wait.
	SettingHabApprovalSeconds   = "supervisor.hab.approval_seconds"    // per approval/reconcile decision
	SettingHabAnswerBaseSeconds = "supervisor.hab.answer_base_seconds" // per ask_human answer, base
	SettingHabReadingWPM        = "supervisor.hab.reading_wpm"         // reading speed, words per minute

	// Harness model roles (docs/harness-settings.md): the models that serve
	// the harness's own background work — context compaction, run titles,
	// knowledge extraction. Empty = fall back down the role cascade (judge
	// model, project default, env default model).
	SettingCompactionModel = "harness.compaction.model"
	SettingTitleModel      = "harness.title.model"
	SettingExtractionModel = "harness.extraction.model"

	// SettingSupervisorIntervalSeconds: the cadence of the background
	// supervisor loop (triage of failed runs, knowledge cases, friction,
	// monitoring — one pass per interval). 0/unset = KERNEL_SUPERVISOR_TRIAGE_INTERVAL,
	// then DefaultSupervisorIntervalSeconds. Every model call of the pass
	// competes with interactive chat at the provider, so the operator — not a
	// compile-time constant — owns how often that happens.
	SettingSupervisorIntervalSeconds = "supervisor.interval_seconds"
)

// DefaultSupervisorIntervalSeconds is the pass cadence when neither the UI
// setting nor the env override says otherwise. Raised from the original
// two minutes: with a dozen case types per pass the loop was re-entering
// back-to-back and the provider was busy well over half the wall clock,
// pushing interactive model calls past the client timeout.
const DefaultSupervisorIntervalSeconds = 300

// Defaults for the human-attention estimate. An approval decision (reading
// the operation summary, deciding) lands around 45 seconds; an ask_human
// answer adds a base 20 seconds for orientation before the typed answer.
const (
	DefaultHabApprovalSeconds   = 45
	DefaultHabAnswerBaseSeconds = 20
	DefaultHabReadingWPM        = 180
)

// SupervisorSettings is the full editable surface of the supervisor panel.
// Embeddings have no model setting: inference is local (rembed in-process),
// the model id travels via KERNEL_EMBEDDINGS_MODEL for operators.
type SupervisorSettings struct {
	JudgeModel      string       `json:"judge_model"`
	VisionModel     string       `json:"vision_model"`
	CompactionModel string       `json:"compaction_model"`
	TitleModel      string       `json:"title_model"`
	ExtractionModel string       `json:"extraction_model"`
	HAB             HumanFactors `json:"hab"`
	// IntervalSeconds is the background-loop cadence; 0 = unset (env, then
	// DefaultSupervisorIntervalSeconds). See SettingSupervisorIntervalSeconds.
	IntervalSeconds int `json:"interval_seconds"`
}

// SupervisorLoopInterval resolves the background-loop cadence: the stored UI
// setting first, the env override second, the default last. Read per pass so
// a saved change lands on the next cycle without a kernel restart.
func (s *Store) SupervisorLoopInterval(ctx context.Context, envValue string) time.Duration {
	if s != nil {
		if raw, err := s.GetSetting(ctx, SettingSupervisorIntervalSeconds); err == nil {
			if seconds, perr := strconv.Atoi(strings.TrimSpace(raw)); perr == nil && seconds > 0 {
				return time.Duration(seconds) * time.Second
			}
		}
	}
	if strings.TrimSpace(envValue) != "" {
		if d, perr := time.ParseDuration(envValue); perr == nil && d > 0 {
			return d
		}
	}
	return time.Duration(DefaultSupervisorIntervalSeconds) * time.Second
}

// HumanFactors carries the human-attention estimate coefficients (HAB) and is
// the operator-facing knob set for docs/supervisor-model.md §5.
type HumanFactors struct {
	ApprovalSeconds   int `json:"approval_seconds"`
	AnswerBaseSeconds int `json:"answer_base_seconds"`
	ReadingWPM        int `json:"reading_wpm"`
}

func (s *Store) settingInt(ctx context.Context, key string, fallback int) int {
	raw, err := s.GetSetting(ctx, key)
	if err != nil || strings.TrimSpace(raw) == "" {
		return fallback
	}
	value, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || value <= 0 {
		return fallback
	}
	return value
}

// HumanFactors resolves the attention-estimate coefficients: setting rows
// first, defaults otherwise.
func (s *Store) HumanFactors(ctx context.Context) (HumanFactors, error) {
	return HumanFactors{
		ApprovalSeconds:   s.settingInt(ctx, SettingHabApprovalSeconds, DefaultHabApprovalSeconds),
		AnswerBaseSeconds: s.settingInt(ctx, SettingHabAnswerBaseSeconds, DefaultHabAnswerBaseSeconds),
		ReadingWPM:        s.settingInt(ctx, SettingHabReadingWPM, DefaultHabReadingWPM),
	}, nil
}

// SupervisorSettings reads the whole panel surface in one call. Missing rows
// read as empty model (feature off) / default coefficients.
func (s *Store) SupervisorSettings(ctx context.Context) (SupervisorSettings, error) {
	judge, err := s.JudgeModelSettingValue(ctx)
	if err != nil {
		return SupervisorSettings{}, err
	}
	vision, err := s.GetSetting(ctx, SettingSupervisorVisionModel)
	if err != nil && err != ErrNotFound {
		return SupervisorSettings{}, err
	}
	compaction, err := s.GetSetting(ctx, SettingCompactionModel)
	if err != nil && err != ErrNotFound {
		return SupervisorSettings{}, err
	}
	title, err := s.GetSetting(ctx, SettingTitleModel)
	if err != nil && err != ErrNotFound {
		return SupervisorSettings{}, err
	}
	extraction, err := s.GetSetting(ctx, SettingExtractionModel)
	if err != nil && err != ErrNotFound {
		return SupervisorSettings{}, err
	}
	hab, err := s.HumanFactors(ctx)
	if err != nil {
		return SupervisorSettings{}, err
	}
	intervalSeconds := 0
	if raw, err := s.GetSetting(ctx, SettingSupervisorIntervalSeconds); err == nil {
		if value, perr := strconv.Atoi(strings.TrimSpace(raw)); perr == nil && value > 0 {
			intervalSeconds = value
		}
	}
	return SupervisorSettings{
		JudgeModel:      judge,
		VisionModel:     vision,
		CompactionModel: compaction,
		TitleModel:      title,
		ExtractionModel: extraction,
		HAB:             hab,
		IntervalSeconds: intervalSeconds,
	}, nil
}

// SaveSupervisorSettings writes the editable values. Empty model strings mean
// "off"; zero/negative HAB values fall back to defaults. Callers validate
// model names against the provider registry before saving.
func (s *Store) SaveSupervisorSettings(ctx context.Context, settings SupervisorSettings) error {
	write := func(key, value string) error {
		if err := s.SetSetting(ctx, key, value); err != nil {
			return fmt.Errorf("write %s: %w", key, err)
		}
		return nil
	}
	if err := write(SettingJudgeModel, strings.TrimSpace(settings.JudgeModel)); err != nil {
		return err
	}
	if err := write(SettingSupervisorVisionModel, strings.TrimSpace(settings.VisionModel)); err != nil {
		return err
	}
	if err := write(SettingCompactionModel, strings.TrimSpace(settings.CompactionModel)); err != nil {
		return err
	}
	if err := write(SettingTitleModel, strings.TrimSpace(settings.TitleModel)); err != nil {
		return err
	}
	if err := write(SettingExtractionModel, strings.TrimSpace(settings.ExtractionModel)); err != nil {
		return err
	}
	hab := settings.HAB
	if hab.ApprovalSeconds <= 0 {
		hab.ApprovalSeconds = DefaultHabApprovalSeconds
	}
	if hab.AnswerBaseSeconds <= 0 {
		hab.AnswerBaseSeconds = DefaultHabAnswerBaseSeconds
	}
	if hab.ReadingWPM <= 0 {
		hab.ReadingWPM = DefaultHabReadingWPM
	}
	if err := write(SettingHabApprovalSeconds, strconv.Itoa(hab.ApprovalSeconds)); err != nil {
		return err
	}
	if err := write(SettingHabAnswerBaseSeconds, strconv.Itoa(hab.AnswerBaseSeconds)); err != nil {
		return err
	}
	if err := write(SettingHabReadingWPM, strconv.Itoa(hab.ReadingWPM)); err != nil {
		return err
	}
	// The interval stores as-is: >0 = explicit cadence, 0 = clear the row
	// semantics (follow env, then the default). DeleteSetting keeps the KV
	// tidy instead of parking an empty value.
	if settings.IntervalSeconds > 0 {
		return write(SettingSupervisorIntervalSeconds, strconv.Itoa(settings.IntervalSeconds))
	}
	return s.DeleteSetting(ctx, SettingSupervisorIntervalSeconds)
}

// JudgeModelSettingValue returns the stored judge model setting ("" = unset).
func (s *Store) JudgeModelSettingValue(ctx context.Context) (string, error) {
	value, err := s.GetSetting(ctx, SettingJudgeModel)
	if err != nil && err != ErrNotFound {
		return "", err
	}
	return value, nil
}
