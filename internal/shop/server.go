package shop

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type Server struct {
	DB               *pgxpool.Pool
	Development      bool
	SMSURL, SMSToken string
}

const (
	seller   = "WHOLESALER"
	customer = "PHARMACY"
)

type User struct {
	ID   string `json:"id"`
	Role string `json:"role"`
	Name string `json:"name"`
}

type failure struct {
	status int
	code   string
}

func (f failure) Error() string { return f.code }

var invalid = failure{400, "invalid"}
var denied = failure{403, "denied"}
var limited = failure{429, "limited"}
var stale = failure{409, "stale"}

func read(r *http.Request, value any) error {
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if d.Decode(value) != nil || d.Decode(new(any)) != io.EOF {
		return invalid
	}
	return nil
}

type action func(http.ResponseWriter, *http.Request, User) (any, error)

func (s *Server) endpoint(role string, fn action) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		limit := int64(65536)
		if r.Pattern == importRoute {
			limit = 5 << 20
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		var user User
		var err error
		var out any
		// Same-origin requests only. Cross-origin forms cannot set this header.
		if r.Method != "GET" && (r.Header.Get("X-PharmaLink") != "web" || strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site")) {
			err = denied
		}
		if err == nil && role != "" {
			err = s.DB.QueryRow(r.Context(), `SELECT u.id::text,u.role::text,COALESCE(w.name,u.phone,u.email)
      FROM web_sessions s JOIN users u ON u.id=s.user_id LEFT JOIN wholesalers w ON w.user_id=u.id
      WHERE s.token_hash=$1 AND s.expires_at>now() AND u.status='ACTIVE' AND (u.role='PHARMACY' OR (u.role='WHOLESALER' AND u.id=(SELECT user_id FROM store_seller)))`, tokenHash(r)).Scan(&user.ID, &user.Role, &user.Name)
			if errors.Is(err, pgx.ErrNoRows) {
				err = failure{401, "session"}
			}
			if err == nil && role != "both" && role != user.Role {
				err = denied
			}
		}
		if err == nil {
			out, err = fn(w, r, user)
		}
		if err != nil {
			var f failure
			if !errors.As(err, &f) {
				log.Printf("%s: %v", r.Pattern, err)
				f = failure{500, "server"}
			}
			w.WriteHeader(f.status)
			out = map[string]string{"error": f.code}
		}
		json.NewEncoder(w).Encode(out)
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("ok")) })
	mux.HandleFunc("POST /api/v1/code", s.endpoint("", s.code))
	mux.HandleFunc("POST /api/v1/verify", s.endpoint("", s.verify))
	mux.HandleFunc("POST /api/v1/login", s.endpoint("", s.login))
	mux.HandleFunc("POST /api/v1/logout", s.endpoint("", s.logout))
	mux.HandleFunc("GET /api/v1/me", s.endpoint("both", func(_ http.ResponseWriter, _ *http.Request, u User) (any, error) { return u, nil }))
	mux.HandleFunc("GET /api/v1/medicines", s.endpoint("both", s.medicines))
	mux.HandleFunc(importRoute, s.endpoint(seller, s.importMedicines))
	mux.HandleFunc("POST /api/v1/medicines", s.endpoint(seller, s.save))
	mux.HandleFunc("PUT /api/v1/medicines/{id}", s.endpoint(seller, s.save))
	mux.HandleFunc("DELETE /api/v1/medicines/{id}", s.endpoint(seller, s.archive))
	mux.HandleFunc("GET /api/v1/orders", s.endpoint("both", s.orders))
	mux.HandleFunc("POST /api/v1/orders", s.endpoint(customer, s.checkout))
	mux.HandleFunc("PATCH /api/v1/orders/{id}", s.endpoint(seller, s.update))
	return mux
}
