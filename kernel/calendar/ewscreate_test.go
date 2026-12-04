package calendar

// Тесты CreateItem (EventWriter): форма запроса (UTC-инстансы, UID,
// SendToNone), разбор успешного ответа и ошибки, отказ на бессмысленных
// входных данных.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestEWSCreateEvent(t *testing.T) {
	var gotPath, gotAction, gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAction = r.Header.Get("SOAPAction")
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">
  <s:Body>
    <m:CreateItemResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages" xmlns:t="http://schemas.microsoft.com/exchange/services/2006/types">
      <m:ResponseMessages>
        <m:CreateItemResponseMessage ResponseClass="Success">
          <m:ResponseCode>NoError</m:ResponseCode>
          <m:Items><t:CalendarItem><t:ItemId Id="AAMkAGI=" ChangeKey="CQAAABY"/></t:CalendarItem></m:Items>
        </m:CreateItemResponseMessage>
      </m:ResponseMessages>
    </m:CreateItemResponse>
  </s:Body>
</s:Envelope>`))
	}))
	defer srv.Close()

	p, err := New(Config{Provider: "ews", URL: srv.URL, Username: `CORP\alice`, Password: "s3cret"})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	writer, ok := p.(EventWriter)
	if !ok {
		t.Fatal("ews provider must implement EventWriter")
	}
	start := time.Date(2026, 12, 7, 10, 0, 0, 0, mustLoc(t, "Asia/Tashkent"))
	end := start.Add(time.Hour)
	uid, err := writer.CreateEvent(context.Background(), NewEvent{
		Title: "Встреча с Ивановым", Location: "Переговорная 3 & он-лайн",
		Start: start, End: end, Busy: true, UID: "temporality-test@temporality",
	})
	if err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	if uid != "temporality-test@temporality" {
		t.Errorf("uid = %q, want the passed one back", uid)
	}
	if gotPath != "/EWS/Exchange.asmx" {
		t.Errorf("path = %q, want /EWS/Exchange.asmx", gotPath)
	}
	if !strings.Contains(gotAction, "CreateItem") {
		t.Errorf("SOAPAction = %q, want CreateItem", gotAction)
	}
	for _, want := range []string{
		`<m:CreateItem SendMeetingInvitations="SendToNone">`,
		`<t:DistinguishedFolderId Id="calendar"/>`,
		`<t:Subject>Встреча с Ивановым</t:Subject>`,
		`<t:Location>Переговорная 3 &amp; он-лайн</t:Location>`,
		// Зона владельца уезжает в UTC-инстанс: сервер сам рендерит в зоне ящика.
		`<t:Start>2026-12-07T05:00:00Z</t:Start>`,
		`<t:End>2026-12-07T06:00:00Z</t:End>`,
		`<t:IsAllDayEvent>false</t:IsAllDayEvent>`,
		`<t:LegacyFreeBusyStatus>Busy</t:LegacyFreeBusyStatus>`,
		`<t:UID>temporality-test@temporality</t:UID>`,
	} {
		if !strings.Contains(gotBody, want) {
			t.Errorf("SOAP body missing %q:\n%s", want, gotBody)
		}
	}
}

func TestEWSCreateEventGeneratesUIDWhenEmpty(t *testing.T) {
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		gotBody = string(raw)
		_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">
  <s:Body><m:CreateItemResponse xmlns:m="http://schemas.microsoft.com/exchange/services/2006/messages">
    <m:ResponseMessages><m:CreateItemResponseMessage ResponseClass="Success"><m:ResponseCode>NoError</m:ResponseCode></m:CreateItemResponseMessage></m:ResponseMessages>
  </m:CreateItemResponse></s:Body>
</s:Envelope>`))
	}))
	defer srv.Close()

	p, _ := New(Config{Provider: "ews", URL: srv.URL})
	writer := p.(EventWriter)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	uid, err := writer.CreateEvent(context.Background(), NewEvent{Title: "Синк", Start: start, End: start.Add(30 * time.Minute)})
	if err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	if !strings.HasPrefix(uid, ewsUIDPrefix) || !strings.Contains(uid, "@temporality") {
		t.Errorf("generated uid = %q, want %s…@temporality", uid, ewsUIDPrefix)
	}
	if !strings.Contains(gotBody, "<t:UID>"+uid+"</t:UID>") {
		t.Errorf("generated uid not in the request body:\n%s", gotBody)
	}
}

func TestEWSCreateEventErrors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.Contains(r.Header.Get("SOAPAction"), "CreateItem") && func() bool {
			raw, _ := io.ReadAll(r.Body)
			return strings.Contains(string(raw), "<t:Subject>Провальная встреча</t:Subject>")
		}():
			_, _ = w.Write([]byte(`<?xml version="1.0" encoding="utf-8"?>
<s:Envelope xmlns:s="http://schemas.xmlsoap.org/soap/envelope/">
  <s:Body>
    <s:Fault><faultcode>s:Client</faultcode><faultstring>Bad request</faultstring>
      <detail><e:ResponseCode xmlns:e="http://schemas.microsoft.com/exchange/services/2006/errors">ErrorInvalidOperation</e:ResponseCode>
      <e:Message xmlns:e="http://schemas.microsoft.com/exchange/services/2006/errors">Calendar folder is not writable.</e:Message></detail>
    </s:Fault>
  </s:Body>
</s:Envelope>`))
		default:
			http.Error(w, "unexpected", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	p, _ := New(Config{Provider: "ews", URL: srv.URL})
	writer := p.(EventWriter)
	start := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)

	// SOAP-фолт сервера — обёрнутая ошибка.
	_, err := writer.CreateEvent(context.Background(), NewEvent{Title: "Провальная встреча", Start: start, End: start.Add(time.Hour)})
	if err == nil || !strings.Contains(err.Error(), "ErrorInvalidOperation") {
		t.Errorf("err = %v, want wrapped SOAP fault with ErrorInvalidOperation", err)
	}

	// Конец раньше начала.
	if _, err := writer.CreateEvent(context.Background(), NewEvent{Title: "x", Start: start.Add(time.Hour), End: start}); err == nil {
		t.Error("start after end must fail")
	}
	// Пустой заголовок.
	if _, err := writer.CreateEvent(context.Background(), NewEvent{Title: "  ", Start: start, End: start.Add(time.Hour)}); err == nil {
		t.Error("empty title must fail")
	}
}
