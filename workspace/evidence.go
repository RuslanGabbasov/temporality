package workspace

// Evidence Package (docs/unified-execution-enviroment.md §12.4): read-only
// методы хранилища для сборки пакета свидетельств. Новых таблиц не требуется —
// пакет строится на запросе из журнала наблюдений и существующих сущностей.

import (
	"context"
	"strings"
)

// ListArtifactsByRun — артефакты, созданные данным раном (origin_run), —
// источник секции «полученные артефакты» пакета свидетельств (§12.4).
// Тела не выгружаются (scanArtifacts чистит content): пакет — каталог
// свидетельств, а не архив содержимого.
func (s *Store) ListArtifactsByRun(ctx context.Context, runID string) ([]Artifact, error) {
	runID = strings.TrimSpace(runID)
	if runID == "" {
		return []Artifact{}, nil
	}
	rows, err := s.pool.Query(ctx,
		`SELECT `+artifactColumns+` FROM workspace_artifact WHERE origin_run = $1 ORDER BY created_at, id`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanArtifacts(rows)
}
