// Command healthcheck exits 0 if the API answers /health: the container image has no shell or
// curl, so Docker's HEALTHCHECK runs this instead.
package main

import (
	"net/http"
	"os"
	"time"
)

func main() {
	client := http.Client{Timeout: 2 * time.Second}
	response, err := client.Get("http://127.0.0.1:8000/health")
	if err != nil || response.StatusCode != http.StatusOK {
		os.Exit(1)
	}
}
