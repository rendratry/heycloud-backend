// Moveapp is the application that TestLiveMove moves. Every POST is stored in
// the database, in a file of its own and in one shared file, so that the test
// can count what is missing.
package main

import (
	"database/sql"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"sync"
	"time"

	_ "github.com/go-sql-driver/mysql"
)

func main() {
	var db *sql.DB
	if os.Getenv("DB_HOST") != "" {
		var err error
		dsn := fmt.Sprintf("%s:%s@tcp(%s:%s)/%s", os.Getenv("DB_USER"), os.Getenv("DB_PASSWORD"), os.Getenv("DB_HOST"), os.Getenv("DB_PORT"), os.Getenv("DB_NAME"))
		if db, err = sql.Open("mysql", dsn); err != nil {
			log.Fatal(err)
		}
		for n := 0; ; n++ {
			if _, err = db.Exec("CREATE TABLE IF NOT EXISTS orders (id BIGINT PRIMARY KEY, body TEXT)"); err == nil {
				break
			}
			if n == 30 {
				log.Fatal(err)
			}
			time.Sleep(time.Second)
		}
	}
	var mu sync.Mutex
	http.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "hello ", r.Header.Get("X-Forwarded-For")) })
	http.HandleFunc("POST /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.Atoi(r.PathValue("id"))
		body, readErr := io.ReadAll(r.Body)
		if err == nil {
			err = readErr
		}
		if err == nil && db != nil {
			_, err = db.Exec("INSERT INTO orders (id, body) VALUES (?, ?)", id, string(body))
		}
		if err == nil {
			err = os.WriteFile(fmt.Sprintf("/data/order %d", id), body, 0o640)
		}
		if err == nil {
			mu.Lock()
			defer mu.Unlock()
			var f *os.File
			if f, err = os.OpenFile("/data/all.log", os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
				_, err = fmt.Fprintln(f, id)
				f.Close()
			}
		}
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		fmt.Fprint(w, id)
	})
	log.Fatal(http.ListenAndServe(":8080", nil))
}
