// The web app exposes only sign-in, medicine listings and orders.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"pharmalink/server/internal/shop"
)

func main() {
	ctx := context.Background()
	url := os.Getenv("DATABASE_URL")
	dev := os.Getenv("APP_ENV") == "development"
	if url == "" && dev {
		url = "postgres://pharmalink:pharmalink@127.0.0.1:5432/pharmalink?sslmode=disable"
	}
	if url == "" {
		log.Fatal("DATABASE_URL required")
	}
	db, err := pgxpool.New(ctx, url)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	if err = db.Ping(ctx); err != nil {
		log.Fatal(err)
	}
	if dev {
		if err := shop.CreateSeller(ctx, db, "wholesaler", "wholesaler", "PharmaLink"); err != nil {
			log.Fatal(err)
		}
	}
	if os.Getenv("SELLER_LOGIN") != "" {
		if err := shop.CreateSeller(ctx, db, os.Getenv("SELLER_LOGIN"), os.Getenv("SELLER_PASSWORD"), os.Getenv("SELLER_NAME")); err != nil {
			log.Fatal(err)
		}
	}
	addr := os.Getenv("HTTP_ADDR")
	if addr == "" {
		addr = "127.0.0.1:8080"
	}
	api := &shop.Server{DB: db, Development: dev, SMSURL: os.Getenv("SMS_URL"), SMSToken: os.Getenv("SMS_TOKEN")}
	srv := http.Server{Addr: addr, Handler: api.Routes(), ReadTimeout: 10 * time.Second, WriteTimeout: 20 * time.Second, IdleTimeout: 60 * time.Second}
	log.Printf("PharmaLink API listening on %s", addr)
	log.Fatal(srv.ListenAndServe())
}
