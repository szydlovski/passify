// Command sqlitewriter is an app with a SQLite database, for tests: it adds
// a row to each of two tables per transaction until it is stopped.
package main

import (
	"database/sql"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	db, err := sql.Open("sqlite", "file:"+os.Args[1]+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err == nil {
		_, err = db.Exec(`CREATE TABLE IF NOT EXISTS a (id INTEGER PRIMARY KEY, x); CREATE TABLE IF NOT EXISTS b (id INTEGER PRIMARY KEY, x)`)
	}
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM)
	for n := 0; err == nil; n++ {
		select {
		case <-stop:
			db.Close()
			fmt.Println("rows", n)
			return
		case <-time.After(time.Millisecond):
			_, err = db.Exec(`BEGIN; INSERT INTO a (x) VALUES (randomblob(300)); INSERT INTO b (x) VALUES (randomblob(300)); COMMIT`)
		}
	}
	fmt.Println(err)
	os.Exit(1)
}
