package calendar

// Запись события в Exchange (режим «собеседник-ассистент», фаза 3): создание
// встречи в календаре владельца через EWS CreateItem. Пакет остаётся
// read-only для синхронизации — запись живёт в отдельном интерфейсе
// EventWriter, который провайдеры реализуют опционально; синхронизация
// никогда не пишет, а созданное событие возвращается в кэш обычным Fetch
// (UID выставляется явно, поэтому детерминистский id строки кэша совпадает).
//
// Времена уходят в Exchange как UTC-инстансы (суффикс Z) — сервер сам
// рендерит их в зоне почтового ящика, и никакой маппинг IANA→Windows
// не нужен. Встреча создаётся без приглашений (SendMeetingInvitations
// SendToNone): ассистент пишет ТОЛЬКО в календарь владельца, чужие
// ящики он не адресует.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// NewEvent is one event to create in the owner's calendar. Start must be
// before End; all-day events are not supported here (the assistant schedules
// meetings, not day banners).
type NewEvent struct {
	Title    string
	Location string
	Start    time.Time
	End      time.Time
	// Busy=false creates a transparent event (LegacyFreeBusyStatus Free).
	Busy bool
	// UID is the iCalendar uid; generated when empty. Pass the same value on
	// a retry to let the server-side dedupe by uid.
	UID string
}

// EventWriter is the optional write capability of a provider: creating one
// event in the connected calendar. Returns the stored uid.
type EventWriter interface {
	CreateEvent(ctx context.Context, ev NewEvent) (string, error)
}

// ewsUIDPrefix namespaces the generated uids; the iCalUid rides the created
// item so the next sync caches it under the deterministic id.
const ewsUIDPrefix = "temporality-"

// CreateEvent creates one calendar item in the connected mailbox's default
// calendar. Идемпотентность на повторе обеспечивает переданный/сгенерированный
// UID; приглашения не отправляются (SendToNone).
func (p *ewsProvider) CreateEvent(ctx context.Context, ev NewEvent) (string, error) {
	if !ev.Start.Before(ev.End) {
		return "", errors.New("ews: конец события должен быть позже начала")
	}
	if strings.TrimSpace(ev.Title) == "" {
		return "", errors.New("ews: заголовок события обязателен")
	}
	uid := strings.TrimSpace(ev.UID)
	if uid == "" {
		raw := make([]byte, 12)
		if _, err := rand.Read(raw); err != nil {
			return "", err
		}
		uid = ewsUIDPrefix + hex.EncodeToString(raw) + "@temporality"
	}
	reqBody := buildCreateItem(ev.Title, ev.Location, ev.Start.UTC().Format(ewsTimeFormat), ev.End.UTC().Format(ewsTimeFormat), ev.Busy, uid)

	do := func() (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, strings.NewReader(reqBody))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "text/xml; charset=utf-8")
		req.Header.Set("SOAPAction", `"http://schemas.microsoft.com/exchange/services/2006/messages/CreateItem"`)
		if err := p.authorize(ctx, req); err != nil {
			return nil, err
		}
		return p.client.Do(req)
	}

	resp, err := do()
	if err != nil {
		return "", mapRequestError("ews", err)
	}
	// A stale cached OAuth2 token: drop it and retry once.
	if resp.StatusCode == http.StatusUnauthorized && p.authKind == "oauth2" {
		resp.Body.Close()
		ewsOAuthTokens.invalidate(p.tokenURL, p.oauthClientID)
		resp, err = do()
		if err != nil {
			return "", mapRequestError("ews", err)
		}
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return "", mapRequestError("ews", err)
	}
	if resp.StatusCode/100 != 2 {
		if fault := parseSOAPFault(body); fault != nil {
			return "", fault
		}
		return "", mapRequestError("ews", &httpStatusError{code: resp.StatusCode})
	}
	if fault := parseSOAPFault(body); fault != nil {
		return "", fault
	}
	if err := parseCreateItemResponse(body); err != nil {
		return "", err
	}
	return uid, nil
}

// buildCreateItem renders the SOAP 1.1 CreateItem envelope. XML escaping rides
// encoding/xml's marshaller — subject and location travel as element chardata.
func buildCreateItem(title, location, start, end string, busy bool, uid string) string {
	freeStatus := "Busy"
	if !busy {
		freeStatus = "Free"
	}
	var locationXML string
	if strings.TrimSpace(location) != "" {
		locationXML = "<t:Location>" + xmlEscapeText(location) + "</t:Location>"
	}
	return `<s:Envelope xmlns:s="` + ewsSOAPNS + `" xmlns:m="` + ewsMsgNS + `" xmlns:t="` + ewsTypesNS + `">` +
		`<s:Body>` +
		`<m:CreateItem SendMeetingInvitations="SendToNone">` +
		`<m:SavedItemFolderId><t:DistinguishedFolderId Id="calendar"/></m:SavedItemFolderId>` +
		`<m:Items><t:CalendarItem>` +
		`<t:Subject>` + xmlEscapeText(title) + `</t:Subject>` +
		locationXML +
		`<t:Start>` + start + `</t:Start>` +
		`<t:End>` + end + `</t:End>` +
		`<t:IsAllDayEvent>false</t:IsAllDayEvent>` +
		`<t:LegacyFreeBusyStatus>` + freeStatus + `</t:LegacyFreeBusyStatus>` +
		`<t:UID>` + xmlEscapeText(uid) + `</t:UID>` +
		`</t:CalendarItem></m:Items>` +
		`</m:CreateItem>` +
		`</s:Body></s:Envelope>`
}

// xmlEscapeText escapes one chardata value without the xml.Header the
// marshaller would add around a struct.
func xmlEscapeText(s string) string {
	var b strings.Builder
	if err := xml.EscapeText(&b, []byte(s)); err != nil {
		return ""
	}
	return b.String()
}

// parseCreateItemResponse verifies the CreateItemResponse: one Success
// ResponseMessage with ResponseCode NoError. The item's ItemId is not the
// uid — the created uid is known to the caller.
func parseCreateItemResponse(body []byte) error {
	var env struct {
		XMLName xml.Name `xml:"http://schemas.xmlsoap.org/soap/envelope/ Envelope"`
		Body    struct {
			CreateItemResponse *struct {
				ResponseMessages struct {
					Messages []struct {
						ResponseClass string `xml:"ResponseClass,attr"`
						ResponseCode  string `xml:"ResponseCode"`
						MessageText   string `xml:"MessageText"`
					} `xml:"CreateItemResponseMessage"`
				} `xml:"ResponseMessages"`
			} `xml:"http://schemas.microsoft.com/exchange/services/2006/messages CreateItemResponse"`
			Fault *ewsFault `xml:"Fault"`
		} `xml:"Body"`
	}
	if err := xml.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("ews: не удалось разобрать ответ сервера: %w", err)
	}
	if env.Body.CreateItemResponse == nil {
		return errors.New("ews: сервер вернул пустой CreateItemResponse")
	}
	msgs := env.Body.CreateItemResponse.ResponseMessages.Messages
	if len(msgs) == 0 {
		return errors.New("ews: в CreateItemResponse нет сообщений ответа")
	}
	msg := msgs[0]
	if !strings.EqualFold(msg.ResponseClass, "Success") || !strings.EqualFold(msg.ResponseCode, "NoError") {
		code := msg.ResponseCode
		if code == "" {
			code = msg.ResponseClass
		}
		return fmt.Errorf("ews: сервер вернул ошибку %s: %s", code, msg.MessageText)
	}
	return nil
}
