package store_test

import (
	"flag"
	"log"
	"os"
	"strconv"
	"testing"
)

const storeTestParallelCap = 2

func TestMain(m *testing.M) {
	flag.Parse()
	explicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "test.parallel" {
			explicit = true
		}
	})
	if !explicit {
		parallel := flag.Lookup("test.parallel").Value
		current, err := strconv.Atoi(parallel.String())
		if err != nil {
			log.Fatalf("read test.parallel: %v", err)
		}
		if current > storeTestParallelCap {
			if err := parallel.Set(strconv.Itoa(storeTestParallelCap)); err != nil {
				log.Fatalf("cap test.parallel: %v", err)
			}
		}
	}
	os.Exit(m.Run())
}
