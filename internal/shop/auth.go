package shop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

var phoneRE = regexp.MustCompile(`^\+992[0-9]{9}$`)
var codeRE = regexp.MustCompile(`^[0-9]{6}$`)

const sessionName = "pl_session"

// ConfigureSeller binds this store once. Restarts cannot replace its owner or password.
func ConfigureSeller(ctx context.Context, db *pgxpool.Pool, login, password, name string) error {
	login, name = strings.TrimSpace(login), strings.TrimSpace(name)
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		// Serialize provisioning across API replicas, including when the table is empty.
		if _, err := tx.Exec(ctx, "LOCK TABLE store_seller IN SHARE ROW EXCLUSIVE MODE"); err != nil {
			return err
		}
		var bound bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM store_seller)").Scan(&bound); err != nil {
			return err
		}
		if bound {
			if login == "" {
				return nil
			}
			var matches bool
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT FROM store_seller s JOIN users u ON u.id=s.user_id WHERE u.email=$1)", login).Scan(&matches); err != nil {
				return err
			}
			if !matches {
				return errors.New("store already has a different seller")
			}
			return nil
		}
		if login != "" && password != "" {
			if name == "" || len(password) < 10 || len(password) > 72 || len(login) > 160 {
				return errors.New("invalid seller name, login or password (10–72 bytes)")
			}
			hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
			if err != nil {
				return err
			}
			if _, err = tx.Exec(ctx, `WITH added AS (
    INSERT INTO users(email,password_hash,role,status) VALUES($1,$2,'WHOLESALER','ACTIVE')
    ON CONFLICT(email) DO NOTHING RETURNING id)
    INSERT INTO wholesalers(user_id,name,country) SELECT id,$3,'TJ' FROM added`, login, string(hash), name); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `INSERT INTO store_seller(user_id)
    SELECT id FROM (
      SELECT u.id, count(*) OVER () AS candidates FROM wholesalers w JOIN users u ON u.id=w.user_id
      WHERE u.status='ACTIVE' AND u.role='WHOLESALER' AND ($1='' OR u.email=$1)
    ) selected WHERE candidates=1`, login)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return errors.New("set SELLER_LOGIN to one active seller or provision with SELLER_NAME and SELLER_PASSWORD")
		}
		return nil
	})
}

func tokenHash(r *http.Request) []byte {
	c, err := r.Cookie(sessionName)
	if err != nil {
		return nil
	}
	h := sha256.Sum256([]byte(c.Value))
	return h[:]
}
func (s *Server) setCookie(w http.ResponseWriter, value string, age int) {
	http.SetCookie(w, &http.Cookie{Name: sessionName, Value: value, MaxAge: age, Path: "/", HttpOnly: true, Secure: !s.Development, SameSite: http.SameSiteStrictMode})
}
func (s *Server) signIn(w http.ResponseWriter, r *http.Request, u User) (any, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return nil, err
	}
	token := base64.RawURLEncoding.EncodeToString(raw[:])
	hash := sha256.Sum256([]byte(token))
	_, err := s.DB.Exec(r.Context(), `INSERT INTO web_sessions (token_hash,user_id,expires_at) VALUES($1,$2,now()+interval '7 days')`, hash[:], u.ID)
	if err != nil {
		return nil, err
	}
	s.setCookie(w, token, 7*86400)
	return u, nil
}
func (s *Server) logout(w http.ResponseWriter, r *http.Request, _ User) (any, error) {
	_, err := s.DB.Exec(r.Context(), "DELETE FROM web_sessions WHERE token_hash=$1", tokenHash(r))
	s.setCookie(w, "", -1)
	return nil, err
}

func (s *Server) limit(ctx context.Context, key string, max int) error {
	var n int
	err := s.DB.QueryRow(ctx, `INSERT INTO login_limits(identifier) VALUES($1)
 ON CONFLICT(identifier) DO UPDATE SET
 hits=CASE WHEN login_limits.started_at < now()-interval '15 minutes' THEN 1 ELSE login_limits.hits+1 END,
 started_at=CASE WHEN login_limits.started_at < now()-interval '15 minutes' THEN now() ELSE login_limits.started_at END
 RETURNING hits`, key).Scan(&n)
	if err != nil {
		return err
	}
	if n > max {
		return limited
	}
	return nil
}

func (s *Server) login(w http.ResponseWriter, r *http.Request, _ User) (any, error) {
	var in struct{ Login, Password string }
	if read(r, &in) != nil || len(in.Login) > 160 || len(in.Password) > 72 {
		return nil, invalid
	}
	login := strings.TrimSpace(in.Login)
	if err := s.limit(r.Context(), "seller:"+login, 15); err != nil {
		return nil, err
	}
	u := User{Role: seller}
	var hash string
	err := s.DB.QueryRow(r.Context(), `SELECT u.id::text,w.name,u.password_hash FROM users u JOIN wholesalers w ON w.user_id=u.id JOIN store_seller owner ON owner.user_id=u.id
 WHERE u.email=$1 AND u.status='ACTIVE' AND u.role='WHOLESALER'`, login).Scan(&u.ID, &u.Name, &hash)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Password)) != nil {
		return nil, failure{401, "credentials"}
	}
	return s.signIn(w, r, u)
}

var smsFailure = failure{503, "sms"}

func (s *Server) send(ctx context.Context, phone, code string) error {
	if !strings.HasPrefix(s.SMSURL, "https://") || s.SMSToken == "" {
		return smsFailure
	}
	data, _ := json.Marshal(map[string]string{"to": phone, "message": "PharmaLink: " + code})
	req, err := http.NewRequestWithContext(ctx, "POST", s.SMSURL, bytes.NewReader(data))
	if err != nil {
		return smsFailure
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.SMSToken)
	client := http.Client{Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return smsFailure
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return smsFailure
	}
	return nil
}
func (s *Server) code(_ http.ResponseWriter, r *http.Request, _ User) (any, error) {
	var in struct{ Phone string }
	if read(r, &in) != nil || !phoneRE.MatchString(in.Phone) {
		return nil, invalid
	}
	ctx := r.Context()
	if err := s.limit(ctx, in.Phone, 6); err != nil {
		return nil, err
	}
	n, err := rand.Int(rand.Reader, big.NewInt(1000000))
	if err != nil {
		return nil, err
	}
	code := fmt.Sprintf("%06d", n)
	hash, err := bcrypt.GenerateFromPassword([]byte(code), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	tag, err := s.DB.Exec(ctx, `INSERT INTO phone_challenges(phone,code_hash) VALUES($1,$2)
 ON CONFLICT(phone) DO UPDATE SET code_hash=excluded.code_hash,sent_at=now(),attempts=0
 WHERE phone_challenges.sent_at<=now()-interval '60 seconds'`, in.Phone, hash)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() == 0 {
		return nil, limited
	}
	if s.Development && s.SMSURL == "" {
		return map[string]string{"devCode": code}, nil
	}
	if err := s.send(ctx, in.Phone, code); err != nil {
		s.DB.Exec(ctx, "DELETE FROM phone_challenges WHERE phone=$1 AND code_hash=$2", in.Phone, hash)
		return nil, err
	}
	return struct{}{}, nil
}

func (s *Server) verify(w http.ResponseWriter, r *http.Request, _ User) (any, error) {
	var in struct{ Phone, Code string }
	if read(r, &in) != nil || !phoneRE.MatchString(in.Phone) || !codeRE.MatchString(in.Code) {
		return nil, invalid
	}
	ctx := r.Context()
	wrong := failure{401, "wrongCode"}
	var hash []byte
	err := s.DB.QueryRow(ctx, `UPDATE phone_challenges SET attempts=attempts+1
 WHERE phone=$1 AND sent_at>now()-interval '5 minutes' AND attempts<5 RETURNING code_hash`, in.Phone).Scan(&hash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, wrong
	}
	if err != nil {
		return nil, err
	}
	if bcrypt.CompareHashAndPassword(hash, []byte(in.Code)) != nil {
		return nil, wrong
	}
	// Exactly one concurrent verification can consume a challenge.
	tag, err := s.DB.Exec(ctx, "DELETE FROM phone_challenges WHERE phone=$1 AND code_hash=$2", in.Phone, hash)
	if err != nil {
		return nil, err
	}
	if tag.RowsAffected() != 1 {
		return nil, wrong
	}
	u := User{Role: customer, Name: in.Phone}
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `INSERT INTO users(phone,password_hash,role,status) VALUES($1,'!','PHARMACY','ACTIVE')
  ON CONFLICT(phone) DO UPDATE SET phone=excluded.phone WHERE users.role='PHARMACY' AND users.status='ACTIVE'
  RETURNING id::text`, in.Phone).Scan(&u.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return denied
		}
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, "INSERT INTO pharmacies(user_id,name) VALUES($1,$2) ON CONFLICT DO NOTHING", u.ID, u.Name)
		return err
	})
	if err != nil {
		return nil, err
	}
	return s.signIn(w, r, u)
}
