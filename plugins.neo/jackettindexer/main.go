package main

import (
	"log"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func main() {
	if err := pluginsdk.Serve(NewJackettPlugin()); err != nil {
		log.Fatal(err)
	}
}
