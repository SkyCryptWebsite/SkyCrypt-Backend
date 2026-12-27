// Command storagebench downloads a sample of real responses for the store's tests that need SKYCRYPT_BENCHDATA.
//
//	go run ./cmd/storagebench fetch -n 150 tiltedhoney   # download a sample into benchdata/
package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/joho/godotenv"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}

	_ = godotenv.Load()
	ctx := context.Background()

	var err error
	switch os.Args[1] {
	case "fetch":
		flags := flag.NewFlagSet("fetch", flag.ExitOnError)
		dir := flags.String("dir", "benchdata", "where raw responses are saved")
		limit := flags.Int("n", 150, "number of players to fetch")
		_ = flags.Parse(os.Args[2:])
		if flags.NArg() == 0 {
			usage()
		}
		err = fetchSample(ctx, *dir, flags.Args(), *limit)
	default:
		usage()
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: storagebench fetch [-dir benchdata] [-n 150] <username>...")
	os.Exit(2)
}
