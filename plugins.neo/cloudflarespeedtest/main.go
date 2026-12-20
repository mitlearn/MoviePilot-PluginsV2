package main

import (
	"log"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func main() {
	if err := pluginsdk.Serve(NewCFSTPlugin()); err != nil {
		log.Fatal(err)
	}
}
