package proxyquality

import (
	"context"
	"encoding/binary"
	"net/netip"
	"os"
	"path/filepath"
	"testing"
)

// ---- tiny synthetic MaxMind DB writer (test-only) ---------------------------

func mmdbCtrl(typeNum, size int) []byte {
	if typeNum <= 7 {
		if size < 29 {
			return []byte{byte(typeNum<<5 | size)}
		}
		if size < 285 {
			return []byte{byte(typeNum<<5 | 29), byte(size - 29)}
		}
		panic("test mmdb size too large")
	}
	if size < 29 {
		return []byte{byte(size), byte(typeNum - 7)}
	}
	panic("test mmdb size too large")
}

func mmdbStr(s string) []byte {
	if len(s) >= 65000 {
		panic("test mmdb string too large")
	}
	return append(mmdbCtrl(2, len(s)), s...)
}

func mmdbU32(v uint32) []byte {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return append(mmdbCtrl(6, 4), b[:]...)
}

func mmdbMap(pairs ...any) []byte {
	if len(pairs)%2 != 0 {
		panic("mmdbMap needs pairs")
	}
	out := mmdbCtrl(7, len(pairs)/2)
	for i := 0; i < len(pairs); i += 2 {
		out = append(out, mmdbStr(pairs[i].(string))...)
		out = append(out, pairs[i+1].([]byte)...)
	}
	return out
}

func mmdbArray(items ...[]byte) []byte {
	out := mmdbCtrl(11, len(items))
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

type mmdbEntry struct {
	addr   netip.Addr
	prefix int
	data   []byte
}

type mmdbTrie struct {
	child [2]*mmdbTrie
	data  []byte
}

func (n *mmdbTrie) insert(bits []byte, prefix int, data []byte) {
	cur := n
	for i := 0; i < prefix; i++ {
		bit := (bits[i>>3] >> (7 - (i & 7))) & 1
		if cur.child[bit] == nil {
			cur.child[bit] = &mmdbTrie{}
		}
		cur = cur.child[bit]
	}
	cur.data = data
}

type mmdbRec struct {
	kind int // 0 empty, 1 node, 2 data
	idx  int
	data []byte
	off  int
}

type mmdbFlat struct {
	rec [2]mmdbRec
}

func buildMMDB(t *testing.T, dbType string, ipVersion int, epoch uint32, entries []mmdbEntry) []byte {
	t.Helper()
	root := &mmdbTrie{}
	for _, e := range entries {
		var bits []byte
		prefix := e.prefix
		if ipVersion == 4 {
			a4 := e.addr.As4()
			bits = a4[:]
		} else if e.addr.Is4() {
			// IPv4 subtree in an IPv6 database lives under 96 zero bits.
			a4 := e.addr.As4()
			bits = make([]byte, 16)
			copy(bits[12:], a4[:])
			prefix += 96
		} else {
			a16 := e.addr.As16()
			bits = a16[:]
		}
		root.insert(bits, prefix, e.data)
	}

	var flat []mmdbFlat
	var walk func(n *mmdbTrie) int
	walk = func(n *mmdbTrie) int {
		idx := len(flat)
		flat = append(flat, mmdbFlat{})
		for side := 0; side < 2; side++ {
			c := n.child[side]
			if c == nil {
				flat[idx].rec[side] = mmdbRec{kind: 0}
				continue
			}
			if c.data != nil {
				flat[idx].rec[side] = mmdbRec{kind: 2, data: c.data}
				continue
			}
			flat[idx].rec[side] = mmdbRec{kind: 1, idx: walk(c)}
		}
		return idx
	}
	walk(root)
	n := len(flat)

	var dataBuf []byte
	for i := range flat {
		for side := 0; side < 2; side++ {
			r := &flat[i].rec[side]
			if r.kind == 2 {
				r.off = len(dataBuf)
				dataBuf = append(dataBuf, r.data...)
			}
		}
	}

	value := func(r mmdbRec) uint32 {
		switch r.kind {
		case 0:
			return uint32(n)
		case 1:
			return uint32(r.idx)
		default:
			return uint32(n + 16 + r.off)
		}
	}
	tree := make([]byte, n*6)
	for i := range flat {
		v := value(flat[i].rec[0])
		tree[i*6] = byte(v >> 16)
		tree[i*6+1] = byte(v >> 8)
		tree[i*6+2] = byte(v)
		v = value(flat[i].rec[1])
		tree[i*6+3] = byte(v >> 16)
		tree[i*6+4] = byte(v >> 8)
		tree[i*6+5] = byte(v)
	}

	meta := mmdbMap(
		"node_count", mmdbU32(uint32(n)),
		"record_size", mmdbU32(24),
		"ip_version", mmdbU32(uint32(ipVersion)),
		"database_type", mmdbStr(dbType),
		"languages", mmdbArray(mmdbStr("en")),
		"binary_format_major_version", mmdbU32(2),
		"binary_format_minor_version", mmdbU32(0),
		"build_epoch", mmdbU32(epoch),
		"description", mmdbMap("en", mmdbStr("synthetic proxyquality fixture")),
	)

	out := append([]byte{}, tree...)
	out = append(out, make([]byte, 16)...)
	out = append(out, dataBuf...)
	out = append(out, "\xab\xcd\xefMaxMind.com"...)
	out = append(out, meta...)
	return out
}

func writeMMDB(t *testing.T, name string, b []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, b, 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func geoCityData(countryCode, country, city, tz string) []byte {
	return mmdbMap(
		"country", mmdbMap("iso_code", mmdbStr(countryCode), "names", mmdbMap("en", mmdbStr(country), "zh-CN", mmdbStr(country))),
		"city", mmdbMap("names", mmdbMap("en", mmdbStr(city), "zh-CN", mmdbStr(city))),
		"location", mmdbMap("time_zone", mmdbStr(tz)),
	)
}

func geoASNData(asn uint32, org string) []byte {
	return mmdbMap(
		"autonomous_system_number", mmdbU32(asn),
		"autonomous_system_organization", mmdbStr(org),
	)
}

func geoISPData(isp, org string, asn uint32, connType string) []byte {
	return mmdbMap(
		"isp", mmdbStr(isp),
		"organization", mmdbStr(org),
		"autonomous_system_number", mmdbU32(asn),
		"autonomous_system_organization", mmdbStr(org),
		"connection_type", mmdbStr(connType),
	)
}

func mustPrefix(t *testing.T, s string) netip.Prefix {
	t.Helper()
	p, err := netip.ParsePrefix(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ---- geo tests --------------------------------------------------------------

func TestQualityGeoAttribution(t *testing.T) {
	prefix := mustPrefix(t, "8.8.8.0/24")
	cityDB := writeMMDB(t, "city.mmdb", buildMMDB(t, "GeoLite2-City", 4, 1704164642,
		[]mmdbEntry{{addr: prefix.Addr(), prefix: prefix.Bits(), data: geoCityData("US", "United States", "Mountain View", "America/Los_Angeles")}}))
	asnDB := writeMMDB(t, "asn.mmdb", buildMMDB(t, "GeoLite2-ASN", 4, 1704164642,
		[]mmdbEntry{{addr: prefix.Addr(), prefix: prefix.Bits(), data: geoASNData(15169, "Google LLC")}}))
	ispDB := writeMMDB(t, "isp.mmdb", buildMMDB(t, "GeoIP2-ISP", 4, 1704164642,
		[]mmdbEntry{{addr: prefix.Addr(), prefix: prefix.Bits(), data: geoISPData("Google Fiber", "Google LLC", 15169, "Cable/DSL")}}))

	g, err := openGeoDatabases(cityDB, asnDB, ispDB)
	if err != nil {
		t.Fatal(err)
	}
	x := Exit{IP: "8.8.8.8", Count: 5}
	g.enrich(&x)
	if x.CountryCode != "US" || x.Country == "" || x.City == "" || x.Timezone != "America/Los_Angeles" {
		t.Fatalf("city fields=%+v", x)
	}
	if x.ASN != 15169 || x.Organization != "Google LLC" {
		t.Fatalf("asn fields=%+v", x)
	}
	if x.ISP != "Google Fiber" || x.NetworkType != "Cable/DSL" {
		t.Fatalf("isp fields=%+v", x)
	}
	if x.Source != "city+asn+isp" || x.DatabaseDate != "2024-01-02" {
		t.Fatalf("source/date=%q/%q", x.Source, x.DatabaseDate)
	}

	// Missing databases never remove the IP or fail attribution.
	x2 := Exit{IP: "8.8.8.8", Count: 2}
	(&geoDatabases{}).enrich(&x2)
	if x2.IP != "8.8.8.8" || x2.Count != 2 || x2.CountryCode != "" {
		t.Fatalf("empty geo changed=%+v", x2)
	}
	g.close()
}

func TestQualityGeoStatusAndEngine(t *testing.T) {
	prefix := mustPrefix(t, "8.8.8.0/24")
	cityDB := writeMMDB(t, "city.mmdb", buildMMDB(t, "GeoLite2-City", 4, 1704164642,
		[]mmdbEntry{{addr: prefix.Addr(), prefix: prefix.Bits(), data: geoCityData("US", "United States", "Mountain View", "America/Los_Angeles")}}))
	node, _, _ := t02SuccessNode(t, 0)
	proxy := newT02Proxy(t, false)
	m := t02Manager(t, t02SlotFromURL(t, proxy.srv.URL), node.Certificate())
	e, err := NewEngine(m, EngineConfig{
		Nodes:  []NodeConfig{{ID: "hk", Region: "HK", Origin: node.URL, TokenFile: t02TokenFile(t, "tok")}},
		CityDB: cityDB, MaxMbps: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if gs := e.GeoStatus(); !gs["city"] || gs["asn"] || gs["isp"] {
		t.Fatalf("geo status=%v", gs)
	}
	rep := e.Measure(context.Background(), t02Measurement(Quick, 0, &t02Admit{}))
	if len(rep.Exits) != 1 || rep.Exits[0].City != "Mountain View" || rep.Exits[0].CountryCode != "US" {
		t.Fatalf("engine exits=%+v", rep.Exits)
	}
	e.Close()
	if gs := e.GeoStatus(); gs["city"] {
		t.Fatalf("geo status after close=%v", gs)
	}
}

func TestQualityGeoIPv6AndNormalization(t *testing.T) {
	p6 := mustPrefix(t, "2606:4700:4700::/48")
	cityDB := writeMMDB(t, "city6.mmdb", buildMMDB(t, "GeoLite2-City", 6, 1704164642,
		[]mmdbEntry{{addr: p6.Addr(), prefix: p6.Bits(), data: geoCityData("US", "United States", "Somewhere", "America/Chicago")}}))
	g, err := openGeoDatabases(cityDB, "", "")
	if err != nil {
		t.Fatal(err)
	}
	x := Exit{IP: "2606:4700:4700::1111", Count: 3}
	g.enrich(&x)
	if x.CountryCode != "US" || x.City != "Somewhere" {
		t.Fatalf("ipv6 geo=%+v", x)
	}
	g.close()

	good := map[string]string{
		"8.8.8.8":              "8.8.8.8",
		"::ffff:8.8.8.8":       "8.8.8.8",
		"2606:4700:4700::1111": "2606:4700:4700::1111",
		"2001:4860:4860::8888": "2001:4860:4860::8888",
	}
	for in, want := range good {
		if got, ok := normalizeExitIP(in); !ok || got != want {
			t.Fatalf("normalize %q -> %q,%v want %q", in, got, ok, want)
		}
	}
	bad := []string{"", "not-an-ip", "127.0.0.1", "10.1.2.3", "172.16.1.1", "192.168.1.1", "169.254.1.1",
		"100.64.1.1", "0.0.0.0", "240.0.0.1", "224.0.0.1", "::1", "fe80::1", "fe80::1%eth0", "203.0.113.5",
		"198.51.100.4", "192.0.2.8", "2001:db8::1", "::ffff:127.0.0.1"}
	for _, in := range bad {
		if got, ok := normalizeExitIP(in); ok {
			t.Fatalf("normalize %q accepted as %q", in, got)
		}
	}
}

func TestQualityGeoDualStackExits(t *testing.T) {
	p4 := mustPrefix(t, "8.8.8.0/24")
	p6 := mustPrefix(t, "2606:4700:4700::/48")
	db := buildMMDB(t, "GeoLite2-City", 6, 1704164642, []mmdbEntry{
		{addr: p4.Addr(), prefix: p4.Bits(), data: geoCityData("US", "United States", "Mountain View", "America/Los_Angeles")},
		{addr: p6.Addr(), prefix: p6.Bits(), data: geoCityData("US", "United States", "Somewhere", "America/Chicago")},
	})
	g, err := openGeoDatabases(writeMMDB(t, "city6.mmdb", db), "", "")
	if err != nil {
		t.Fatal(err)
	}
	exits := buildExits([]string{"8.8.8.8", "2606:4700:4700::1111"}, map[string]int{"8.8.8.8": 5, "2606:4700:4700::1111": 2}, g)
	if len(exits) != 2 {
		t.Fatalf("exits=%+v", exits)
	}
	if exits[0].City != "Mountain View" || exits[1].City != "Somewhere" {
		t.Fatalf("dual stack geo=%+v", exits)
	}
	g.close()
}

func TestQualityGeoRejectsWrongDatabaseType(t *testing.T) {
	p := mustPrefix(t, "8.8.8.0/24")
	for _, epoch := range []uint32{0, ^uint32(0)} {
		path := writeMMDB(t, "date.mmdb", buildMMDB(t, "GeoLite2-ASN", 4, epoch,
			[]mmdbEntry{{addr: p.Addr(), prefix: p.Bits(), data: geoASNData(1, "x")}}))
		if _, err := openGeoDatabases("", path, ""); err == nil {
			t.Fatal("invalid build date accepted")
		}
	}
	wrong := writeMMDB(t, "wrong.mmdb", buildMMDB(t, "GeoLite2-ASN", 4, 1704164642,
		[]mmdbEntry{{addr: p.Addr(), prefix: p.Bits(), data: geoASNData(1, "x")}}))
	if _, err := openGeoDatabases(wrong, "", ""); err == nil {
		t.Fatal("city database accepted an ASN database")
	}
	// A non-MMDB file is also rejected.
	bad := filepath.Join(t.TempDir(), "bad.mmdb")
	if err := os.WriteFile(bad, []byte("not a database"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := openGeoDatabases("", bad, ""); err == nil {
		t.Fatal("garbage mmdb accepted")
	}
}
