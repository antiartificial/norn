package main

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
)

func main() {
	http.HandleFunc("/readyz", func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("ready")) })
	if len(os.Args) == 2 && os.Args[1] == "--loopback-test" {
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(listener.Addr().(*net.TCPAddr).Port)
		log.Fatal(http.Serve(listener, nil))
	}
	log.Fatal(http.ListenAndServe(":8080", nil))
}
