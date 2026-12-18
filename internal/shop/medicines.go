package shop

import (
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const today = "(now() AT TIME ZONE 'Asia/Dushanbe')::date"

type Medicine struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Seller   string `json:"seller"`
	SellerID string `json:"sellerId"`
	Price    string `json:"price"`
	Currency string `json:"currency"`
	Expiry   string `json:"expiry"`
	Expired  bool   `json:"expired"`
	Version  string `json:"version"`
}

func (s *Server) medicines(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	rows, err := s.DB.Query(r.Context(), `SELECT o.id::text,o.name,w.name,w.user_id::text,o.display_price::text,o.currency,
 COALESCE(o.expiry_date::text,''),COALESCE(o.expiry_date<`+today+`,true),o.updated_at::text
 FROM wholesaler_offers o JOIN wholesalers w ON o.wholesaler_id=w.user_id JOIN users a ON a.id=w.user_id
 WHERE o.is_active AND a.status='ACTIVE' AND
 (($1::boolean AND o.wholesaler_id=$2) OR (NOT $1 AND o.expiry_date>=`+today+` AND o.display_price>0))
 ORDER BY o.updated_at DESC,o.id`, u.Role == seller, u.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Medicine])
}

var priceRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,7})(\.[0-9]{1,4})?$`)

type listing struct{ Name, Price, Currency, Expiry string }

func (m listing) valid() bool {
	_, err := time.Parse(time.DateOnly, m.Expiry)
	return err == nil && m.Expiry >= "0001-01-01" && m.Name != "" && utf8.RuneCountInString(m.Name) <= 150 &&
		priceRE.MatchString(m.Price) && strings.Trim(m.Price, "0.") != "" && (m.Currency == "TJS" || m.Currency == "USD")
}

func (s *Server) save(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	var m listing
	if read(r, &m) != nil {
		return nil, invalid
	}
	m.Name = strings.TrimSpace(m.Name)
	if !m.valid() {
		return nil, invalid
	}
	args := []any{u.ID, m.Name, m.Price, m.Currency, m.Expiry}
	sql := `INSERT INTO wholesaler_offers(wholesaler_id,name,display_price,currency,expiry_date)
 VALUES($1,$2,$3::text::numeric,$4,$5::text::date)`
	if r.Method == "PUT" {
		id, err := uuid.Parse(r.PathValue("id"))
		if err != nil {
			return nil, invalid
		}
		args = append(args, id)
		sql = `UPDATE wholesaler_offers SET name=$2,display_price=$3::text::numeric,currency=$4,expiry_date=$5::text::date
  WHERE wholesaler_id=$1 AND id=$6 AND is_active`
	}
	tag, err := s.DB.Exec(r.Context(), sql, args...)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, stale
	}
	return nil, nil
}
func (s *Server) archive(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		return nil, invalid
	}
	tag, err := s.DB.Exec(r.Context(), "UPDATE wholesaler_offers SET is_active=false WHERE id=$1 AND wholesaler_id=$2 AND is_active", id, u.ID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, stale
	}
	return nil, nil
}
