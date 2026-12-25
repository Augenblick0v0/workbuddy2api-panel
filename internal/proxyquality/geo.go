package proxyquality

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
	"time"

	mmdb "github.com/oschwald/maxminddb-golang"
)

// geoDatabases is the read-only, locally licensed attribution store. A missing
// database is not an error: attribution just stays unknown and network scores
// are unaffected. A present but unreadable or mislabeled database is rejected
// at startup rather than silently ignored.
type geoDatabases struct {
	city *geoReader
	asn  *geoReader
	isp  *geoReader
}

type geoReader struct {
	reader *mmdb.Reader
	date   string
	kind   string
}

func openGeoDatabases(cityPath, asnPath, ispPath string) (*geoDatabases, error) {
	g := &geoDatabases{}
	var err error
	if g.city, err = openGeoReader(cityPath, "city"); err != nil {
		g.close()
		return nil, err
	}
	if g.asn, err = openGeoReader(asnPath, "asn"); err != nil {
		g.close()
		return nil, err
	}
	if g.isp, err = openGeoReader(ispPath, "isp"); err != nil {
		g.close()
		return nil, err
	}
	return g, nil
}

func openGeoReader(path, kind string) (*geoReader, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	reader, err := mmdb.Open(path)
	if err != nil {
		return nil, fmt.Errorf("proxyquality: %s database unreadable", kind)
	}
	typ := strings.ToLower(reader.Metadata.DatabaseType)
	want := false
	switch kind {
	case "city":
		want = strings.Contains(typ, "city")
	case "asn":
		want = strings.Contains(typ, "asn")
	case "isp":
		want = strings.Contains(typ, "isp")
	}
	if !want {
		_ = reader.Close()
		return nil, fmt.Errorf("proxyquality: %s database has an unexpected type", kind)
	}
	epoch := int64(reader.Metadata.BuildEpoch)
	if epoch <= 0 || epoch > time.Now().Unix() {
		_ = reader.Close()
		return nil, fmt.Errorf("proxyquality: %s database has an invalid date", kind)
	}
	date := time.Unix(epoch, 0).UTC().Format("2006-01-02")
	return &geoReader{reader: reader, date: date, kind: kind}, nil
}

func (g *geoDatabases) close() {
	if g == nil {
		return
	}
	for _, r := range []*geoReader{g.city, g.asn, g.isp} {
		if r != nil && r.reader != nil {
			_ = r.reader.Close()
			r.reader = nil
		}
	}
}

type geoCityRecord struct {
	City struct {
		Names map[string]string `maxminddb:"names"`
	} `maxminddb:"city"`
	Country struct {
		ISOCode string            `maxminddb:"iso_code"`
		Names   map[string]string `maxminddb:"names"`
	} `maxminddb:"country"`
	Location struct {
		TimeZone string `maxminddb:"time_zone"`
	} `maxminddb:"location"`
}

type geoASNRecord struct {
	Number uint   `maxminddb:"autonomous_system_number"`
	Org    string `maxminddb:"autonomous_system_organization"`
}

type geoISPRecord struct {
	ISP            string `maxminddb:"isp"`
	Organization   string `maxminddb:"organization"`
	Number         uint   `maxminddb:"autonomous_system_number"`
	Org            string `maxminddb:"autonomous_system_organization"`
	ConnectionType string `maxminddb:"connection_type"`
}

func geoName(names map[string]string) string {
	if len(names) == 0 {
		return ""
	}
	for _, key := range []string{"zh-CN", "zh-Hans", "en", "en-US"} {
		if v := strings.TrimSpace(names[key]); v != "" {
			return v
		}
	}
	bestKey := ""
	for k := range names {
		if bestKey == "" || k < bestKey {
			bestKey = k
		}
	}
	return names[bestKey]
}

// enrich fills geo fields in place. Lookup failures are intentionally silent:
// attribution never fails or changes a network result.
func (g *geoDatabases) enrich(x *Exit) {
	if g == nil || x == nil || x.IP == "" {
		return
	}
	addr, err := netip.ParseAddr(x.IP)
	if err != nil {
		return
	}
	ip := net.IP(addr.AsSlice())
	var sources []string
	var latest string

	if g.city != nil && g.city.reader != nil {
		var rec geoCityRecord
		if _, ok, err := g.city.reader.LookupNetwork(ip, &rec); err == nil && ok {
			if code := strings.TrimSpace(rec.Country.ISOCode); code != "" {
				x.CountryCode = code
			}
			if name := geoName(rec.Country.Names); name != "" {
				x.Country = name
			}
			if name := geoName(rec.City.Names); name != "" {
				x.City = name
			}
			if tz := strings.TrimSpace(rec.Location.TimeZone); tz != "" {
				x.Timezone = tz
			}
			sources = append(sources, "city")
			latest = laterDate(latest, g.city.date)
		}
	}
	if g.asn != nil && g.asn.reader != nil {
		var rec geoASNRecord
		if _, ok, err := g.asn.reader.LookupNetwork(ip, &rec); err == nil && ok {
			if rec.Number != 0 {
				x.ASN = uint32(rec.Number)
			}
			if org := strings.TrimSpace(rec.Org); org != "" {
				x.Organization = org
			}
			sources = append(sources, "asn")
			latest = laterDate(latest, g.asn.date)
		}
	}
	if g.isp != nil && g.isp.reader != nil {
		var rec geoISPRecord
		if _, ok, err := g.isp.reader.LookupNetwork(ip, &rec); err == nil && ok {
			// An ASN organization is not an ISP name. Only the ISP database's
			// own isp field may answer that question.
			if v := strings.TrimSpace(rec.ISP); v != "" {
				x.ISP = v
			}
			if v := strings.TrimSpace(rec.ConnectionType); v != "" {
				x.NetworkType = v
			}
			if x.ASN == 0 && rec.Number != 0 {
				x.ASN = uint32(rec.Number)
			}
			if x.Organization == "" {
				x.Organization = strings.TrimSpace(rec.Org)
			}
			sources = append(sources, "isp")
			latest = laterDate(latest, g.isp.date)
		}
	}
	if len(sources) > 0 {
		x.Source = strings.Join(sources, "+")
		x.DatabaseDate = latest
	}
}

func laterDate(a, b string) string {
	if b > a {
		return b
	}
	return a
}

var nonPublicExitPrefixes = []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("198.51.100.0/24"),
	netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("2001:db8::/32"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("255.255.255.255/32"),
}

// normalizeExitIP returns the canonical textual form of a valid public exit
// address. IPv4-mapped IPv6 addresses are unmapped first; zone-scoped,
// loopback, private, link-local, multicast, unspecified and documentation
// ranges are rejected. The synthetic UI sample is the only place that may use
// documentation addresses: live measurements never accept them.
func normalizeExitIP(raw string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(raw))
	if err != nil || !addr.IsValid() || addr.Zone() != "" {
		return "", false
	}
	addr = addr.Unmap()
	if !addr.IsValid() || addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() || addr.IsMulticast() || addr.IsUnspecified() || !addr.IsGlobalUnicast() {
		return "", false
	}
	for _, p := range nonPublicExitPrefixes {
		if p.Contains(addr) {
			return "", false
		}
	}
	return addr.String(), true
}

// DatabaseDates is a read-only public status view. Never expose file paths.
func (e *Engine) DatabaseDates() map[string]string {
	e.geoMu.RLock()
	defer e.geoMu.RUnlock()
	out := map[string]string{"city": "", "asn": "", "isp": ""}
	if g := e.geo; g != nil {
		for _, r := range []*geoReader{g.city, g.asn, g.isp} {
			if r != nil {
				out[r.kind] = r.date
			}
		}
	}
	return out
}
