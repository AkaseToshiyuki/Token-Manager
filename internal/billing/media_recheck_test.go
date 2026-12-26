package billing

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AkaseToshiyuki/TokenManager/internal/apikey"
	"github.com/AkaseToshiyuki/TokenManager/internal/catalog"
	"github.com/AkaseToshiyuki/TokenManager/internal/inference"
	"github.com/AkaseToshiyuki/TokenManager/internal/metering"
	"github.com/AkaseToshiyuki/TokenManager/internal/scheduler"
)

type mediaRecheckCatalog struct {
	localCatalog
	calls int
}

func (c *mediaRecheckCatalog) GetDispatchModel(ctx context.Context, name string, grants []string) (catalog.DispatchModel, error) {
	m, err := c.localCatalog.GetDispatchModel(ctx, name, grants)
	c.calls++
	if c.calls == 1 {
		m.Targets[0].PolicyJSON = `{"capabilities":{"vision":true,"video":true}}`
	} else {
		m.Revision++
	}
	return m, err
}

func TestMediaRecheckReleasesBudgetAndAllowsInvoice(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ code, part string }{
		{"vision_unavailable", `{"type":"image_url","image_url":{"url":"data:image/png;base64,` + base64.StdEncoding.EncodeToString(buf.Bytes()) + `"}}`},
		{"video_unavailable", `{"type":"video_url","video_url":{"url":"data:video/mp4;base64,AAAAGGZ0eXBpc29tAAACAGlzb21tcDQx"}}`},
	} {
		t.Run(tc.code, func(t *testing.T) {
			f := newBillingFixture(t)
			assignStreamPrice(t, f)
			limit := int64(2000)
			if _, err := f.repository.SaveMoneyBudget(f.ctx, MoneyBudget{APIKeyID: "key-1", Currency: "CNY", Limit: &limit}); err != nil {
				t.Fatal(err)
			}
			meter, err := metering.NewRepository(f.database.DB())
			if err != nil {
				t.Fatal(err)
			}
			c := &mediaRecheckCatalog{}
			svc, err := inference.NewService(c, scheduler.NewBroker(), inference.Options{Meter: meter, OnMeteringError: func(err error) { t.Errorf("metering: %v", err) }})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(`{"model":"logical/chat","messages":[{"role":"user","content":[`+tc.part+`]}],"stream":true}`))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			svc.ServeChat(w, req, apikey.Principal{APIKeyID: "key-1", Revision: 1, ModelGrants: []string{"logical-1"}})
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tc.code) || c.calls < 2 {
				t.Fatalf("http=%d catalog calls=%d", w.Code, c.calls)
			}
			var status, code string
			var attempts, reserved, charged, holds int64
			err = f.database.DB().QueryRow(`SELECT status,error_code,attempt_count,quota_reserved_tokens,quota_charge_tokens,(SELECT COUNT(*) FROM money_holds) FROM logical_requests`).Scan(&status, &code, &attempts, &reserved, &charged, &holds)
			if err != nil {
				t.Fatal(err)
			}
			if status != "failed" || code != tc.code || attempts != 0 || reserved <= 0 || charged != 0 || holds != 0 {
				t.Fatalf("status=%s code=%s attempts=%d reserved=%d charged=%d holds=%d", status, code, attempts, reserved, charged, holds)
			}
			*f.now = time.Now().UTC().Add(time.Minute)
			invoice, err := f.repository.GenerateInvoice(f.ctx, GenerateInvoiceInput{APIKeyID: "key-1", Currency: "CNY", PeriodStart: f.now.Add(-time.Hour).UnixMilli(), PeriodEnd: f.now.UnixMilli()})
			if err != nil || invoice.RequestCount != 0 || invoice.TotalAmount != 0 {
				t.Fatalf("invoice count=%d total=%d err=%v", invoice.RequestCount, invoice.TotalAmount, err)
			}
		})
	}
}
