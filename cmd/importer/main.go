package main

import (
	"flag"
	"log"

	"github.com/ptijjo/optiligne_back/internal/importer"
)

func main() {
	network := flag.String(
		"network",
		"",
		"Code du réseau GTFS à importer",
	)

	source := flag.String(
		"source",
		"",
		"Dossier source GTFS",
	)

	flag.Parse()

	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments")
	}

	if *network == "" && *source == "" {
		if err := importer.Run(); err != nil {
			log.Fatal(err)
		}

		return
	}

	if *network == "" || *source == "" {
		log.Fatal("-network and -source must be provided together")
	}

	if err := importer.RunNetwork(
		*network,
		*source,
	); err != nil {
		log.Fatal(err)
	}
}