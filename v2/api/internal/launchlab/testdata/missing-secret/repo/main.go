package main

import (
	"log"
	"net/http"
)

func main() {
	if os.Getenv("DATABASE_URL") == "" {
		log.Fatal("missing database configuration")
	}
	http.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ready")) })
	log.Fatal(http.ListenAndServe(":8080", nil))
}
