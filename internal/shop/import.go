package shop

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/xuri/excelize/v2"
)

const importRoute = "POST /api/v1/medicines/import"
const maxMedicines = 1000

var (
	badFile  = failure{400, "badWorkbook"}
	tooLarge = failure{413, "importLimit"}
)

type importRow struct {
	Number int `json:"number"`
	listing
	Expired   bool     `json:"expired"`
	Duplicate bool     `json:"duplicate"`
	Errors    []string `json:"errors,omitempty"`
}

type importReport struct {
	Rows       []importRow `json:"rows"`
	Ready      int         `json:"ready"`
	Duplicates int         `json:"duplicates"`
	Invalid    int         `json:"invalid"`
	Added      int         `json:"added"`
}

var importHeaders = map[string]string{
	"medicine name": "name", "name": "name", "название лекарства": "name", "название": "name", "наименование": "name", "номи дору": "name",
	"price": "price", "цена": "price", "нарх": "price",
	"currency": "currency", "валюта": "currency", "асъор": "currency",
	"expiry date": "expiry", "expiry": "expiry", "годен до": "expiry", "срок годности": "expiry", "муҳлати истифода": "expiry",
	"manufacturer": "producer", "producer": "producer", "производитель": "producer", "истеҳсолкунанда": "producer",
	"sale unit": "unit", "unit": "unit", "единица продажи": "unit", "воҳиди фурӯш": "unit",
	"out of stock": "soldOut", "soldout": "soldOut", "нет в наличии": "soldOut", "дастрас нест": "soldOut",
}

func headerColumns(cells []string) map[string]int {
	cols := map[string]int{}
	for i, v := range cells {
		key := importHeaders[strings.ToLower(strings.TrimSpace(v))]
		if key == "" {
			continue
		}
		if _, exists := cols[key]; exists {
			return nil
		}
		cols[key] = i
	}
	for _, key := range []string{"name", "price", "currency", "expiry"} {
		if _, ok := cols[key]; !ok {
			return nil
		}
	}
	return cols
}

func excelDate(value string, mac bool) string {
	for _, format := range []string{time.DateOnly, "2.1.2006", "2/1/2006", time.RFC3339} {
		if d, err := time.Parse(format, value); err == nil && d.Year() > 0 {
			return d.Format(time.DateOnly)
		}
	}
	// Excel stores calendar dates as day numbers in either the 1900 or 1904 system.
	if n, err := strconv.ParseFloat(value, 64); err == nil && n >= 1 && n <= 2958465 && n == float64(int(n)) && (mac || n != 60) {
		if d, err := excelize.ExcelDateToTime(n, mac); err == nil && d.Year() <= 9999 {
			return d.Format(time.DateOnly)
		}
	}
	return ""
}

func parseRow(number int, v map[string]string, mac bool) importRow {
	row := importRow{Number: number, listing: listing{
		Name: v["name"], Producer: v["producer"], Unit: v["unit"],
		Price: strings.ReplaceAll(v["price"], ",", "."), Currency: strings.ToUpper(v["currency"]), Expiry: excelDate(v["expiry"], mac),
	}}
	row.Errors = row.fieldErrors()
	switch strings.ToLower(v["soldOut"]) {
	case "yes", "true", "1", "да", "ҳа":
		row.SoldOut = true
	case "", "no", "false", "0", "нет", "не":
	default:
		row.Errors = append(row.Errors, "soldOut")
	}
	return row
}

func parseWorkbook(data []byte) ([]importRow, error) {
	if !bytes.HasPrefix(data, []byte("PK\x03\x04")) {
		return nil, badFile
	}
	book, err := excelize.OpenReader(bytes.NewReader(data), excelize.Options{UnzipSizeLimit: 32 << 20, UnzipXMLSizeLimit: 8 << 20, RawCellValue: true})
	if err != nil {
		return nil, badFile
	}
	defer book.Close()
	sheets := book.GetSheetList()
	if len(sheets) == 0 {
		return nil, badFile
	}
	sheet := sheets[0]
	props, err := book.GetWorkbookProps()
	if err != nil {
		return nil, badFile
	}
	mac := props.Date1904 != nil && *props.Date1904
	rows, err := book.Rows(sheet)
	if err != nil {
		return nil, badFile
	}
	defer rows.Close()
	var cols map[string]int
	var result []importRow
	for i := 1; rows.Next(); i++ {
		if i > 10000 {
			return nil, tooLarge
		}
		cells, err := rows.Columns(excelize.Options{RawCellValue: true})
		if err != nil {
			return nil, badFile
		}
		if cols == nil {
			cols = headerColumns(cells)
			if cols == nil && i >= 20 {
				break
			}
			continue
		}
		if len(cells) == 0 {
			continue
		}
		fields := map[string]string{}
		formula := false
		for key, index := range cols {
			if index >= len(cells) {
				continue
			}
			cell, _ := excelize.CoordinatesToCellName(index+1, i)
			f, err := book.GetCellFormula(sheet, cell)
			if err != nil {
				return nil, badFile
			}
			if f != "" {
				formula = true
			}
			if value := strings.TrimSpace(cells[index]); value != "" {
				if utf8.RuneCountInString(value) > 512 {
					return nil, badFile
				}
				fields[key] = value
			}
		}
		if len(fields) == 0 && !formula {
			continue
		}
		if len(result) >= maxMedicines {
			return nil, tooLarge
		}
		row := parseRow(i, fields, mac)
		if formula {
			row.Errors = append(row.Errors, "excelFormula")
		}
		result = append(result, row)
	}
	if rows.Error() != nil {
		return nil, badFile
	}
	if cols == nil {
		return nil, failure{400, "badHeaders"}
	}
	if len(result) == 0 {
		return nil, failure{400, "emptyWorkbook"}
	}
	return result, nil
}

// A repeated batch in the same currency is not a price or availability update.
func batchKey(name, producer, unit, expiry, currency string) [5]string {
	return [5]string{strings.ToLower(strings.TrimSpace(name)), strings.ToLower(strings.TrimSpace(producer)), strings.ToLower(strings.TrimSpace(unit)), expiry, currency}
}

func (s *Server) importMedicines(_ http.ResponseWriter, r *http.Request, u User) (any, error) {
	mode := r.URL.Query().Get("mode")
	if mode != "preview" && mode != "commit" {
		return nil, invalid
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			return nil, tooLarge
		}
		return nil, badFile
	}
	parsed, err := parseWorkbook(data)
	if err != nil {
		return nil, err
	}
	report := importReport{Rows: parsed}
	ctx := r.Context()
	err = pgx.BeginFunc(ctx, s.DB, func(tx pgx.Tx) error {
		// Serialize imports before checking existing batches to make retries safe.
		if mode == "commit" {
			if _, err := tx.Exec(ctx, "SELECT user_id FROM store_seller WHERE user_id=$1 FOR UPDATE", u.ID); err != nil {
				return err
			}
		}
		var date string
		if err := tx.QueryRow(ctx, "SELECT "+today+"::text").Scan(&date); err != nil {
			return err
		}
		existing, err := tx.Query(ctx, `SELECT name,COALESCE(producer,''),sale_unit,expiry_date::text,currency
    FROM wholesaler_offers WHERE wholesaler_id=$1 AND is_active AND expiry_date IS NOT NULL`, u.ID)
		if err != nil {
			return err
		}
		seen := map[[5]string]bool{}
		var name, producer, unit, expiry, currency string
		_, err = pgx.ForEachRow(existing, []any{&name, &producer, &unit, &expiry, &currency}, func() error {
			seen[batchKey(name, producer, unit, expiry, currency)] = true
			return nil
		})
		if err != nil {
			return err
		}
		batch := &pgx.Batch{}
		for i := range report.Rows {
			m := &report.Rows[i]
			m.Expired = m.Expiry != "" && m.Expiry < date
			if len(m.Errors) > 0 {
				report.Invalid++
				continue
			}
			key := batchKey(m.Name, m.Producer, m.Unit, m.Expiry, m.Currency)
			if seen[key] {
				m.Duplicate = true
				report.Duplicates++
				continue
			}
			seen[key] = true
			report.Ready++
			batch.Queue(insertListing, u.ID, m.Name, m.Price, m.Currency, m.Expiry, m.Producer, m.Unit, m.SoldOut)
		}
		if mode == "preview" || report.Invalid > 0 || report.Ready == 0 {
			return nil
		}
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			return err
		}
		report.Added = report.Ready
		return nil
	})
	return report, err
}
