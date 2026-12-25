package proxyquality

import (
	"encoding/json"
	mmdb "github.com/oschwald/maxminddb-golang"
	bolt "go.etcd.io/bbolt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestQualityContract(t *testing.T) {
	b, e := os.ReadFile("../panel/testdata/proxy_quality.json")
	if e != nil {
		t.Fatal(e)
	}
	var overview struct {
		Slots map[string]struct {
			Latest Report `json:"latest"`
		} `json:"slot_summaries"`
	}
	if e = json.Unmarshal(b, &overview); e != nil {
		t.Fatal(e)
	}
	r := overview.Slots["slot-1"].Latest
	if r.Generation != 3 || r.Quality.Score == nil || *r.Quality.Score != 96 || r.Success != 5 || r.Download.Mbps == nil || *r.Download.Mbps != 33.55 {
		t.Fatal("contract fixture mismatch")
	}
	path := filepath.Join(t.TempDir(), "quality-contract.db")
	db, e := bolt.Open(path, 0600, &bolt.Options{Timeout: time.Second})
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if e = db.Update(func(tx *bolt.Tx) error {
		bucket, e := tx.CreateBucket([]byte("fixture"))
		if e != nil {
			return e
		}
		return bucket.Put([]byte("overview"), b)
	}); e != nil {
		t.Fatal(e)
	}
	if e = db.View(func(tx *bolt.Tx) error {
		if len(tx.Bucket([]byte("fixture")).Get([]byte("overview"))) != len(b) {
			t.Error("short read")
		}
		return nil
	}); e != nil {
		t.Fatal(e)
	}
	if reader, e := mmdb.FromBytes(b); e == nil {
		reader.Close()
		t.Fatal("non-MMDB bytes accepted")
	}
}
