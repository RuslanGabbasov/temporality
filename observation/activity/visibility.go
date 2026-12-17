package activity

// Семантика доступа по уровням visibility (docs/agent-observability.md §14).
// Сервер не полагается на visibility, переданное источником: нормализатор
// назначает уровень сам (заявление источника может только ужимать правила
// сервера), а представления фильтруются по допуску читателя (Clearance).
//
// Ограничение модели: полноценной командной модели (членство, участники) в
// системе нет, поэтому VisibilityTeam трактуется как уровень «в пределах ACL
// рана» — событие видно всем, кому доступен run. Место для сужения по членству
// отмечено в VisibleTo/FilterVisible.

// NormalizeVisibility приводит заявленный уровень к словарю §14: пустое —
// user по умолчанию, устаревший debug — internal (deprecated-алиас), любое
// неизвестное значение источника — internal: заявление с ошибкой не должно
// открывать событие шире служебного уровня.
func NormalizeVisibility(declared Visibility) Visibility {
	switch declared {
	case "", VisibilityUser, VisibilityTeam, VisibilityInternal, VisibilityRestricted:
		if declared == "" {
			return VisibilityUser
		}
		return declared
	case VisibilityDebug:
		return VisibilityInternal
	default:
		return VisibilityInternal
	}
}

// visibilityRank — «плотность» уровня видимости: больше — уже. Заявление
// источника и правила сервера сравниваются по нему — итоговый уровень не
// может быть шире самого узкого из них (§14).
func visibilityRank(visibility Visibility) int {
	switch visibility {
	case VisibilityUser:
		return 0
	case VisibilityTeam:
		return 1
	case VisibilityInternal:
		return 2
	default:
		// restricted и неизвестные уровни — самые узкие.
		return 3
	}
}

// tighterVisibility — итоговый уровень из заявления источника и правила
// сервера: берётся более узкий.
func tighterVisibility(declared, serverRule Visibility) Visibility {
	if visibilityRank(declared) >= visibilityRank(serverRule) {
		return declared
	}
	return serverRule
}

// Clearance — допуск читателя (§14). Назначается платформой (роль/право) и
// применяется сервером до отдачи событий и агрегатов Activity UI.
type Clearance int

const (
	// ClearanceUser — обычный читатель: user и team; internal и restricted
	// скрыты.
	ClearanceUser Clearance = iota
	// ClearanceInternal — служебные представления (техническая трасса):
	// дополнительно internal; restricted по-прежнему скрыто.
	ClearanceInternal
	// ClearanceRestricted — специальные полномочия (§14): видно всё.
	ClearanceRestricted
)

// VisibleTo — решение о показе события читателю с данным допуском (§14):
// user — всегда, team — в пределах допуска (см. ограничение модели выше),
// internal — с допуском к служебным данным, restricted — только со
// спецполномочиями. Устаревший debug читается как internal.
func (e Event) VisibleTo(clearance Clearance) bool {
	switch e.Visibility {
	case VisibilityRestricted:
		return clearance >= ClearanceRestricted
	case VisibilityInternal, VisibilityDebug:
		return clearance >= ClearanceInternal
	default:
		// user, team и неизвестные уровни готового события — user-уровень.
		return true
	}
}

// FilterVisible — серверный фильтр видимости: отбрасывает события выше допуска
// читателя. Sequence не перенумеровывается — это позиция события в журнале;
// постраничная отдача нумерует свою страницу от after_sequence сама.
func FilterVisible(events []Event, clearance Clearance) []Event {
	out := make([]Event, 0, len(events))
	for _, event := range events {
		if event.VisibleTo(clearance) {
			out = append(out, event)
		}
	}
	return out
}
