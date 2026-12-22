package shop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestListing(t *testing.T) {
	m := listing{Name: "A", Price: "1.50", Currency: "TJS", Expiry: "2028-02-29"}
	if !m.valid() {
		t.Fatal("valid rejected")
	}
	for _, p := range []string{"-1", "0", "0.0000", "99.99999", "NaN", "1e9", "100000000"} {
		m.Price = p
		if m.valid() {
			t.Fatalf("accepted %q", p)
		}
	}
	m.Price = "1"
	m.Expiry = "2027-02-29"
	if m.valid() {
		t.Fatal("accepted impossible date")
	}
}

// Run against a separate migrated test database. No SMS is sent.
func TestShop(t *testing.T) {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("set TEST_DATABASE_URL")
	}
	ctx := context.Background()
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server := &Server{DB: db, Development: true}
	handler := server.Routes()
	request := func(cookie *http.Cookie, method, path string, body any, status int, out any) *http.Cookie {
		t.Helper()
		data, _ := json.Marshal(body)
		r := httptest.NewRequest(method, "/api/v1/"+path, bytes.NewReader(data))
		r.Header.Set("X-PharmaLink", "web")
		if cookie != nil {
			r.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s %s got %d %s", method, path, w.Code, w.Body.String())
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
		if c := w.Result().Cookies(); len(c) > 0 {
			return c[0]
		}
		return cookie
	}
	login := uuid.NewString()
	if err = ConfigureSeller(ctx, db, login, login, "Test seller"); err != nil {
		t.Fatal(err)
	}
	var sellerUser User
	wh := request(nil, "POST", "login", map[string]string{"login": login, "password": login}, 200, &sellerUser)
	request(nil, "POST", "code", map[string]string{"phone": "+98123456789"}, 400, nil)
	number := fmt.Sprintf("+992%09d", time.Now().UnixNano()%1000000000)
	// A missing production gateway must never fall back to showing the code.
	server.Development = false
	request(nil, "POST", "code", map[string]string{"phone": number}, 503, nil)
	server.Development = true
	var challenge struct{ DevCode string }
	request(nil, "POST", "code", map[string]string{"phone": number}, 200, &challenge)
	input := map[string]string{"phone": number, "code": challenge.DevCode}
	buyer := request(nil, "POST", "verify", input, 200, nil)
	request(nil, "POST", "verify", input, 401, nil)
	request(nil, "GET", "medicines", nil, 401, nil)
	request(buyer, "POST", "medicines", nil, 403, nil)
	request(wh, "POST", "orders", nil, 403, nil)
	for _, m := range []listing{{Name: "Expired", Price: "1", Currency: "USD", Expiry: "2000-01-01"}, {Name: "One", Producer: "Factory", Unit: "Box", Price: "1.25", Currency: "USD", Expiry: "2099-01-01"}, {Name: "Two", Price: "15", Currency: "TJS", Expiry: "2099-01-01"}} {
		request(wh, "POST", "medicines", m, 200, nil)
	}
	var all, visible []Medicine
	request(wh, "GET", "medicines", nil, 200, &all)
	request(buyer, "GET", "medicines", nil, 200, &visible)
	var items []line
	for _, m := range visible {
		items = append(items, line{uuid.MustParse(m.ID), 2, m.Version})
	}
	if len(all) != 3 || len(items) != 2 {
		t.Fatal("unexpected catalog filtering")
	}
	var expired line
	for _, m := range all {
		if m.Expired {
			expired = line{uuid.MustParse(m.ID), 2, m.Version}
		}
	}
	request(buyer, "POST", "orders", map[string]any{"items": append(items, expired)}, 409, nil)
	var orders []struct {
		ID, Total, Currency, Status, Address string
		Items                                []struct{ Producer, Unit string }
	}
	request(buyer, "GET", "orders", nil, 200, &orders)
	if len(orders) != 0 {
		t.Fatal("partial checkout")
	}
	request(buyer, "POST", "orders", map[string]any{"items": items, "address": strings.Repeat("a", 301)}, 400, nil)
	request(buyer, "POST", "orders", map[string]any{"items": items, "address": "  Office 1 "}, 200, nil)
	request(wh, "GET", "orders", nil, 200, &orders)
	if len(orders) != 2 {
		t.Fatal("currencies must be separated")
	}
	otherLogin := uuid.NewString()
	if err = ConfigureSeller(ctx, db, otherLogin, otherLogin, "Other"); err == nil {
		t.Fatal("seller replaced")
	}
	// An existing legacy account must not be able to sign in, reuse a session or sell.
	var otherID, foreignID, foreignVersion string
	err = db.QueryRow(ctx, `WITH added AS (
 INSERT INTO users(email,password_hash,role,status) SELECT $1,password_hash,'WHOLESALER','ACTIVE' FROM users WHERE id=$2 RETURNING id)
 INSERT INTO wholesalers(user_id,name) SELECT id,'Legacy' FROM added RETURNING user_id::text`, otherLogin, sellerUser.ID).Scan(&otherID)
	if err != nil {
		t.Fatal(err)
	}
	request(nil, "POST", "login", map[string]string{"login": otherLogin, "password": login}, 401, nil)
	rec := httptest.NewRecorder()
	if _, err = server.signIn(rec, httptest.NewRequest("GET", "/", nil), User{ID: otherID, Role: seller}); err != nil {
		t.Fatal(err)
	}
	other := rec.Result().Cookies()[0]
	request(other, "GET", "orders", nil, 401, nil)
	request(other, "PATCH", "orders/"+orders[0].ID, map[string]string{"status": "CANCELED"}, 401, nil)
	request(other, "DELETE", "medicines/"+items[0].ID.String(), nil, 401, nil)
	err = db.QueryRow(ctx, `INSERT INTO wholesaler_offers(wholesaler_id,name,display_price,currency,expiry_date)
 VALUES($1,'Hidden',1,'TJS','2099-01-01') RETURNING id::text,updated_at::text`, otherID).Scan(&foreignID, &foreignVersion)
	if err != nil {
		t.Fatal(err)
	}
	request(buyer, "GET", "medicines", nil, 200, &visible)
	if len(visible) != 2 {
		t.Fatal("foreign listing visible")
	}
	request(buyer, "POST", "orders", map[string]any{"items": []line{{uuid.MustParse(foreignID), 1, foreignVersion}}}, 409, nil)
	for _, o := range orders {
		if o.Address != "Office 1" || len(o.Items) != 1 || (o.Currency == "USD" && (o.Items[0].Unit != "Box" || o.Items[0].Producer != "Factory")) {
			t.Fatal(o)
		}
		if o.Total != map[string]string{"USD": "2.5000", "TJS": "30.0000"}[o.Currency] {
			t.Fatal(o)
		}
		request(wh, "PATCH", "orders/"+o.ID, map[string]string{"status": "CONFIRMED"}, 200, nil)
	}
	request(wh, "PUT", "medicines/"+items[0].ID.String(), listing{Name: "Changed", SoldOut: true, Price: "40", Currency: "USD", Expiry: "2099-01-01"}, 200, nil)
	request(buyer, "POST", "orders", map[string]any{"items": items}, 409, nil)
	request(buyer, "GET", "medicines", nil, 200, &visible)
	for _, m := range visible {
		if m.ID == items[0].ID.String() {
			if !m.SoldOut {
				t.Fatal("stock flag not saved")
			}
			items[0].Version = m.Version
			request(buyer, "POST", "orders", map[string]any{"items": items}, 409, nil)
		}
	}
	testImport(t, handler, wh, buyer)
	request(buyer, "POST", "logout", nil, 200, nil)
	request(buyer, "GET", "me", nil, 401, nil)
}
