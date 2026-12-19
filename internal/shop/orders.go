package shop

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type line struct {
	ID      uuid.UUID `json:"id"`
	Qty     int       `json:"qty"`
	Version string    `json:"version"`
}

func (s *Server) checkout(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	var in struct {
		Items   []line
		Address string
	}
	if read(r, &in) != nil || len(in.Items) < 1 || len(in.Items) > 100 {
		return nil, invalid
	}
	in.Address = strings.TrimSpace(in.Address)
	if utf8.RuneCountInString(in.Address) > 300 {
		return nil, invalid
	}
	ctx := r.Context()
	orders := map[string]string{}
	seen := map[uuid.UUID]bool{}
	// One transaction covers both currencies in the basket.
	err := pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		for _, item := range in.Items {
			if seen[item.ID] || item.Qty < 1 || item.Qty > 999 || item.Version == "" {
				return invalid
			}
			seen[item.ID] = true
			var sellerID, currency string
			err := tx.QueryRow(ctx, `SELECT o.wholesaler_id::text,o.currency FROM wholesaler_offers o
    JOIN store_seller s ON s.user_id=o.wholesaler_id JOIN users a ON s.user_id=a.id WHERE o.id=$1 AND o.is_active AND a.status='ACTIVE'
    AND NOT o.sold_out AND o.display_price>0 AND o.expiry_date>=`+today+` AND o.updated_at::text=$2 FOR SHARE`, item.ID, item.Version).Scan(&sellerID, &currency)
			if errors.Is(err, pgx.ErrNoRows) {
				return stale
			}
			if err != nil {
				return err
			}
			id, ok := orders[currency]
			if !ok {
				err = tx.QueryRow(ctx, `INSERT INTO orders(pharmacy_id,wholesaler_id,status,currency,delivery_address)
    VALUES($1,$2,'CREATED',$3,$4) RETURNING id::text`, u.ID, sellerID, currency, in.Address).Scan(&id)
				if err != nil {
					return err
				}
				orders[currency] = id
			}
			_, err = tx.Exec(ctx, `INSERT INTO order_items(order_id,offer_id,item_name,producer,qty,unit_price,line_total,expiry_date,sale_unit)
   SELECT $1,id,name,producer,$2::int,display_price,display_price*$2::int,expiry_date,sale_unit FROM wholesaler_offers WHERE id=$3`, id, item.Qty, item.ID)
			if err != nil {
				return err
			}
		}
		for _, id := range orders {
			_, err := tx.Exec(ctx, `UPDATE orders SET total_amount=(SELECT sum(line_total) FROM order_items WHERE order_id=$1) WHERE id=$1`, id)
			if err != nil {
				return err
			}
		}
		return nil
	})
	return nil, err
}

func (s *Server) orders(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	rows, err := s.DB.Query(r.Context(), `SELECT json_build_object('id',o.id,'date',o.created_at,'status',o.status,
 'address',o.delivery_address,'contact',CASE WHEN $1::boolean THEN a.phone ELSE w.name END,'currency',o.currency,'total',o.total_amount::text,
 'items',(SELECT json_agg(json_build_object('name',i.item_name,'producer',i.producer,'unit',i.sale_unit,'price',i.unit_price::text,'qty',i.qty,'expiry',i.expiry_date) ORDER BY i.item_name)
 FROM order_items i WHERE i.order_id=o.id))
 FROM orders o JOIN users a ON a.id=o.pharmacy_id JOIN store_seller s ON s.user_id=o.wholesaler_id JOIN wholesalers w ON w.user_id=s.user_id
 WHERE CASE WHEN $1 THEN o.wholesaler_id ELSE o.pharmacy_id END=$2 ORDER BY o.created_at DESC`, u.Role == seller, u.ID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[json.RawMessage])
}

func (s *Server) update(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	var in struct{ Status string }
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil || read(r, &in) != nil || (in.Status != "CONFIRMED" && in.Status != "CANCELED") {
		return nil, invalid
	}
	tag, err := s.DB.Exec(r.Context(), `UPDATE orders SET status=$1::order_status WHERE id=$2 AND wholesaler_id=$3 AND status='CREATED'
 AND ($1='CANCELED' OR NOT EXISTS(SELECT 1 FROM order_items i WHERE i.order_id=$2 AND (i.expiry_date IS NULL OR i.expiry_date<`+today+`)))`, in.Status, id, u.ID)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, stale
	}
	return nil, nil
}
