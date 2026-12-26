package main

import (
	"fmt"
	"os"

	"github.com/4Nest/moviepilot-neo-go/pkg/pluginsdk"
)

func main() {
	if err := pluginsdk.Serve(newPlugin()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
