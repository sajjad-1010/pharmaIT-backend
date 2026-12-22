# PharmaLink web API

The active Go service uses PostgreSQL. It exposes only phone verification, wholesaler sign-in, medicine listings and orders. The previous modules, worker and documents in docs/ are historical and are not part of the web deployment. Use docker-compose.yml on its own.

## Local development

Use a fresh local database. From this directory run

```sh
docker compose up -d --wait postgres
docker compose run --rm migrate
APP_ENV=development go run ./cmd/api
```

Alternatively copy .env.example to .env and run `docker compose up --build`. Start the Next.js application from pharmaIT-front. The API listens at http://127.0.0.1:8080 and Next proxies /api/v1. Set DATABASE_URL for a different database when running Go directly.

In development, a wholesaler with login and password both set to `wholesaler` is inserted if missing. No existing password is overwritten. Customers enter +992 and nine digits. With no SMS_URL the development UI displays the random one-time code. Codes expire after five minutes, allow five attempts and can be resent after one minute.

## Production configuration

Use a separate production database and credentials. Back up existing data before applying migrations. Migration 12 labels existing offers TJS, preserves old orders and hides offers without dates from customers. Check any legacy prices before going live. Dates are inclusive in Asia/Dushanbe. A mixed basket creates one order per currency in a single transaction.

* Use APP_ENV=production, HTTPS, a private API behind Next and a strong database password. Never expose the development server or reuse the development DB in production.
* Set SMS_URL to an HTTPS gateway accepting a JSON POST with `to` (international phone) and `message`. SMS_TOKEN is sent as a bearer token. A 2xx response means accepted. Without these settings production SMS sign-in is unavailable. Configure SMS volume limits at the gateway.
* Migration 13 adds a single store owner. On first start set SELLER_LOGIN to an existing active wholesaler, or set SELLER_LOGIN, SELLER_NAME and SELLER_PASSWORD (10–72 bytes) to provision a new one. Without configuration, production can bind the only active wholesaler. With multiple existing wholesalers, select the owner explicitly. Remove the credentials after provisioning. The binding persists across restarts. Other sellers, their listings and historical orders stay in the database and are excluded from the storefront.
* Sessions use an HttpOnly cookie and expire after seven days. Periodically purge expired web_sessions, phone_challenges older than five minutes and login_limits older than 15 minutes.

## Tests

`go test ./internal/shop ./cmd/api` runs unit tests. Set TEST_DATABASE_URL to a separate migrated, disposable PostgreSQL database to include integration tests. They create test accounts and orders without sending messages.

Migration 14 adds a seller-managed sold-out flag, sale units and an optional delivery address. Apply it before deploying the API. Availability is a listing status, not an inventory count. Orders retain the unit, manufacturer and address at checkout, including both orders for mixed currencies. The service takes no online payment and schedules no delivery.

## Seller Excel import

Use Go 1.24+ for local builds. POST the raw .xlsx bytes to `/api/v1/medicines/import?mode=preview` with the seller session and `X-PharmaLink: web`. Send the same bytes with `mode=commit` after confirmation. Each response includes the original row numbers, field errors, duplicates and counts. A commit validates the workbook again and inserts the new entries in one transaction only if every entry is valid. Repeated batches leave current prices and availability intact.

Only the first sheet is read. Use the frontend template or put the required headers (Medicine name, Price, Currency, Expiry date) in the first 20 rows. Optional columns are Manufacturer, Sale unit and Out of stock. Use positive prices with at most four decimals and Excel dates, YYYY-MM-DD or DD.MM.YYYY. The parser accepts EN, RU and TJ headings. Limits are 1,000 nonempty entries, 10,000 physical rows, 5 MiB uploaded and 32 MiB expanded. A reverse proxy must allow the upload size.
