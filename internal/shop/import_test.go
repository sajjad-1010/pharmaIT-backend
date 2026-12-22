package shop

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"
)

func workbook(t *testing.T, rows ...[]any) []byte {
	t.Helper()
	f := excelize.NewFile()
	defer f.Close()
	for i, row := range rows {
		cell, _ := excelize.CoordinatesToCellName(1, i+1)
		if err := f.SetSheetRow("Sheet1", cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	data, err := f.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
func TestParseWorkbook(t *testing.T) {
	for _, data := range [][]byte{nil, []byte("corrupt"), workbook(t, []any{"Name", "Price"}), workbook(t, []any{"Name", "Price", "Currency", "Expiry"})} {
		if _, err := parseWorkbook(data); err == nil {
			t.Fatal("invalid file accepted")
		}
	}
	rows, err := parseWorkbook(workbook(t, []any{"Title"}, nil,
		[]any{"Нарх", "Асъор", "Годен до", "Название", "Нет в наличии", "Единица продажи", "Производитель"},
		[]any{"4,25", "tjs", "31.12.2030", "One", "Да", "Box", "Factory"}, nil,
		[]any{3.15, "USD", time.Date(2028, 2, 29, 0, 0, 0, 0, time.UTC), "Two"},
		[]any{-1, "eur", "2029-02-29", "", "unknown"}))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].Price != "4.25" || rows[0].Currency != "TJS" || !rows[0].SoldOut || rows[0].Producer != "Factory" || rows[0].Unit != "Box" || rows[1].Number != 6 || rows[1].Expiry != "2028-02-29" || len(rows[2].Errors) != 5 {
		t.Fatalf("%+v", rows)
	}
	if excelDate("1", true) != "1904-01-02" || excelDate("60", false) != "" {
		t.Fatal("incorrect epoch")
	}
	more := make([][]any, maxMedicines+2)
	more[0] = []any{"Name", "Price", "Currency", "Expiry"}
	for i := 1; i < len(more); i++ {
		more[i] = []any{"A", "1", "USD", "2030-01-01"}
	}
	if _, err := parseWorkbook(workbook(t, more...)); !errors.Is(err, tooLarge) {
		t.Fatalf("limit: %v", err)
	}
}
func testImport(t *testing.T, h http.Handler, wh, buyer *http.Cookie) {
	t.Helper()
	send := func(cookie *http.Cookie, mode string, data []byte, status int) importReport {
		t.Helper()
		req := httptest.NewRequest("POST", "/api/v1/medicines/import?mode="+mode, bytes.NewReader(data))
		req.Header.Set("X-PharmaLink", "web")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%d %s", rec.Code, rec.Body.String())
		}
		var result importReport
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	head := []any{"Name", "Price", "Currency", "Expiry", "Out of stock"}
	a := []any{"Imported", 12.5, "TJS", "2031-06-01", "yes"}
	b := []any{"Imported", 1.5, "USD", "2001-06-01", "no"}
	data := workbook(t, head, a, b, a)
	send(nil, "commit", data, 401)
	send(buyer, "preview", data, 403)
	send(buyer, "commit", data, 403)
	send(wh, "commit", make([]byte, 5<<20+1), 413)
	bad := send(wh, "commit", workbook(t, head, a, []any{"Bad", -1, "USD", "2030-05-10"}), 200)
	if bad.Invalid != 1 || bad.Added != 0 {
		t.Fatal(bad)
	}
	preview := send(wh, "preview", data, 200)
	if preview.Added != 0 || preview.Ready != 2 || preview.Duplicates != 1 || !preview.Rows[1].Expired || preview.Rows[0].Name != "Imported" {
		t.Fatal(preview)
	}
	if report := send(wh, "commit", data, 200); report.Added != 2 {
		t.Fatal(report)
	}
	if report := send(wh, "commit", data, 200); report.Added != 0 || report.Duplicates != 3 {
		t.Fatal(report)
	}
}
