// Command crlgen builds netload's embedded certificate revocation list
// (revlist.gz) from the CRLs that publicly trusted TLS CAs disclose in
// the Common CA Database (CCADB).
//
// It downloads CCADB's AllCertificateRecordsCSVFormatV5 report and the
// corresponding certificate PEMs, selects unexpired, non-revoked CAs
// trusted for TLS server authentication, fetches each disclosed full and
// partitioned CRL politely (bounded concurrency, timeouts and retries),
// verifies every CRL signature against its issuer certificate, and
// extracts:
//
//   - all revoked intermediate CA certificates (any reasonCode), and
//   - leaf certificates revoked with reasonCode keyCompromise (1).
//
// If the compressed output exceeds -max-bytes (default 2 MiB), all
// revoked intermediates are kept and key-compromise leaves are restricted
// to the most recent N days so the embedded list stays within budget.
//
// Run via `go generate ./netload` (or directly with local cached CSVs).
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultV5URL  = "https://ccadb.my.salesforce-sites.com/ccadb/AllCertificateRecordsCSVFormatV5"
	defaultPEMURL = "https://ccadb.my.salesforce-sites.com/ccadb/AllCertificatePEMsCSVFormat?NotBeforeDecade=%d"
	maxCSVBytes   = 64 << 20
	maxPerHost    = 4
	userAgent     = "Ombrine-crlgen/1.0 (+https://ombrine.org)"
)

type caRecord struct {
	Owner      string
	Name       string
	RecordType string
	FP         string
	ParentFP   string
	ValidFrom  string
	ValidTo    string
	RevStatus  string
	TLSCapable bool
	FullCRLs   []string
	PartCRLs   []string
	Cert       *x509.Certificate
	SPKIHash   [32]byte
}

type crlTask struct {
	URL        string
	Host       string
	IsPart     bool
	Issuers    []*caRecord
	OwnerLabel string
}

type fetchFailure struct {
	URL    string `json:"url"`
	Owner  string `json:"owner"`
	Stage  string `json:"stage"`
	Reason string `json:"reason"`
}

type genReport struct {
	BuildDate           string         `json:"buildDate"`
	SourceCAs           int            `json:"sourceCAs"`
	RootCAs             int            `json:"rootCAs"`
	IntermediateCAs     int            `json:"intermediateCAs"`
	UniqueCRLURLs       int            `json:"uniqueCRLURLs"`
	FullCRLURLs         int            `json:"fullCRLURLs"`
	PartitionedCRLURLs  int            `json:"partitionedCRLURLs"`
	VerifiedCRLs        int            `json:"verifiedCRLs"`
	SkippedDeltaCRLs    int            `json:"skippedDeltaCRLs"`
	SkippedIndirectCRLs int            `json:"skippedIndirectCRLs"`
	ExpiredCRLs         int            `json:"expiredCRLs"`
	FailedCRLs          int            `json:"failedCRLs"`
	FailureSummary      map[string]int `json:"failureSummary"`
	TotalCRLEntriesSeen uint64         `json:"totalCRLEntriesSeen"`
	IntermediateRevoked int            `json:"intermediateRevoked"`
	LeafKeyCompAll      int            `json:"leafKeyCompAll"`
	LeafKeyCompKept     int            `json:"leafKeyCompKept"`
	LeafMaxAgeDays      uint16         `json:"leafMaxAgeDays"`
	LeafAgeHistogram    map[string]int `json:"leafAgeHistogram"`
	TotalOutputEntries  int            `json:"totalOutputEntries"`
	RawBytes            int            `json:"rawBytes"`
	GzipBytes           int            `json:"gzipBytes"`
	AllLeavesGzipBytes  int            `json:"allLeavesGzipBytes"`
	DurationSeconds     float64        `json:"durationSeconds"`
	SampleFailures      []fetchFailure `json:"sampleFailures"`
	FailuresByOwner     map[string]int `json:"failuresByOwner"`
}

type entryRecord struct {
	isIntermediate bool
	revDate        time.Time
}

func main() {
	v5Flag := flag.String("v5", defaultV5URL, "CCADB AllCertificateRecordsCSVFormatV5 URL or local file")
	pemURLFlag := flag.String("pem-url", defaultPEMURL, "CCADB AllCertificatePEMsCSVFormat URL template with %d decade")
	pemDirFlag := flag.String("pem-dir", "", "optional local directory containing pems_1990.csv..pems_2020.csv")
	outFlag := flag.String("out", "revlist.gz", "output gzipped revocation list path")
	reportFlag := flag.String("report", "", "optional JSON report output path")
	concurrencyFlag := flag.Int("concurrency", 8, "max concurrent CRL downloads (1..8)")
	timeoutFlag := flag.Duration("timeout", 30*time.Second, "per-request HTTP timeout")
	retriesFlag := flag.Int("retries", 2, "retries on transient CRL fetch failures")
	maxBytesFlag := flag.Int("max-bytes", 2<<20, "max compressed output size before leaf-age cutoff")
	leafAgeFlag := flag.Int("leaf-max-age-days", 0, "explicit key-compromise leaf age cutoff in days (0 = auto if > max-bytes)")
	dateFlag := flag.String("date", "", "build date YYYY-MM-DD (default UTC today)")
	saveSamplesFlag := flag.String("save-samples", "", "optional directory to save a few small verified CRLs for testdata")
	flag.Parse()

	start := time.Now()
	conc := *concurrencyFlag
	if conc < 1 {
		conc = 1
	}
	if conc > 8 {
		conc = 8
	}

	if *leafAgeFlag < 0 || *leafAgeFlag > 65535 {
		fail(fmt.Errorf("invalid -leaf-max-age-days %d: must be in 0..65535", *leafAgeFlag))
	}

	buildTime := time.Now().UTC()
	if *dateFlag != "" {
		t, err := time.Parse("2006-01-02", *dateFlag)
		if err != nil {
			fail(fmt.Errorf("invalid -date %q: %w", *dateFlag, err))
		}
		buildTime = t
	}
	buildDate := buildTime.Format("2006-01-02")

	client := &http.Client{
		Timeout: *timeoutFlag,
		Transport: &http.Transport{
			MaxIdleConns:        conc * 2,
			MaxIdleConnsPerHost: maxPerHost,
			MaxConnsPerHost:     maxPerHost,
			IdleConnTimeout:     60 * time.Second,
			DisableCompression:  false,
		},
	}

	fmt.Fprintf(os.Stderr, "crlgen: loading CCADB V5 records from %s\n", *v5Flag)
	v5Bytes, err := loadResource(client, *v5Flag, maxCSVBytes)
	if err != nil {
		fail(fmt.Errorf("load CCADB V5: %w", err))
	}

	decades := []int{1990, 2000, 2010, 2020}
	// Include 2030 if clock is in 2030+.
	if buildTime.Year() >= 2030 {
		decades = append(decades, (buildTime.Year()/10)*10)
	}
	pems, err := loadPEMs(client, *pemDirFlag, *pemURLFlag, decades)
	if err != nil {
		fail(fmt.Errorf("load CCADB PEMs: %w", err))
	}
	fmt.Fprintf(os.Stderr, "crlgen: loaded %d certificate PEMs\n", len(pems))

	allCAs, tlsCAs, knownIntermediates, err := parseCCADB(v5Bytes, pems, buildDate)
	if err != nil {
		fail(fmt.Errorf("parse CCADB: %w", err))
	}
	rootCount, intCount := 0, 0
	for _, ca := range tlsCAs {
		if ca.RecordType == "Root Certificate" {
			rootCount++
		} else {
			intCount++
		}
	}
	fmt.Fprintf(os.Stderr, "crlgen: %d total CCADB rows, %d unexpired TLS CAs (%d roots, %d intermediates), %d known intermediate keys\n",
		len(allCAs), len(tlsCAs), rootCount, intCount, len(knownIntermediates))

	tasks, fullCount, partCount := buildCRLTasks(tlsCAs)
	fmt.Fprintf(os.Stderr, "crlgen: fetching %d unique CRL URLs (%d full, %d partitioned) with concurrency=%d\n",
		len(tasks), fullCount, partCount, conc)

	// Run concurrent polite fetches.
	var (
		mu              sync.Mutex
		entries         = make(map[revKey]entryRecord)
		failures        []fetchFailure
		failSummary     = make(map[string]int)
		failByOwner     = make(map[string]int)
		verifiedCRLs    atomic.Int64
		skippedDelta    atomic.Int64
		skippedIndirect atomic.Int64
		expiredCRLs     atomic.Int64
		totalSeen       atomic.Uint64
		doneCount       atomic.Int64
		savedRoot       int
		savedLeaf       int
	)

	// Per-host concurrency limiter so no single CA host gets more than maxPerHost parallel requests.
	var hostMu sync.Mutex
	hostSems := make(map[string]chan struct{})
	getHostSem := func(host string) chan struct{} {
		hostMu.Lock()
		defer hostMu.Unlock()
		sem, ok := hostSems[host]
		if !ok {
			sem = make(chan struct{}, maxPerHost)
			hostSems[host] = sem
		}
		return sem
	}

	taskCh := make(chan crlTask, conc*2)
	var wg sync.WaitGroup
	for i := 0; i < conc; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskCh {
				hsem := getHostSem(task.Host)
				hsem <- struct{}{}
				raw, stage, ferr := fetchWithRetry(client, task.URL, *retriesFlag)
				<-hsem

				n := doneCount.Add(1)
				if n%2000 == 0 || int(n) == len(tasks) {
					fmt.Fprintf(os.Stderr, "crlgen: progress %d/%d CRLs (verified=%d, seen=%d)\n",
						n, len(tasks), verifiedCRLs.Load(), totalSeen.Load())
				}

				if ferr != nil {
					mu.Lock()
					failures = append(failures, fetchFailure{URL: task.URL, Owner: task.OwnerLabel, Stage: stage, Reason: ferr.Error()})
					failSummary[stage+": "+classifyErr(ferr)]++
					failByOwner[task.OwnerLabel]++
					mu.Unlock()
					continue
				}

				hdr, err := ParseCRLHeader(raw)
				if err != nil {
					mu.Lock()
					failures = append(failures, fetchFailure{URL: task.URL, Owner: task.OwnerLabel, Stage: "parse", Reason: err.Error()})
					failSummary["parse: "+err.Error()]++
					failByOwner[task.OwnerLabel]++
					mu.Unlock()
					continue
				}
				if hdr.IsDelta {
					skippedDelta.Add(1)
					continue
				}
				if hdr.IsIndirect {
					skippedIndirect.Add(1)
					continue
				}

				var matched *caRecord
				for _, cand := range task.Issuers {
					if hdr.VerifySignature(cand.Cert) == nil {
						matched = cand
						break
					}
				}
				if matched == nil {
					mu.Lock()
					failures = append(failures, fetchFailure{URL: task.URL, Owner: task.OwnerLabel, Stage: "verify", Reason: "signature/issuer mismatch"})
					failSummary["verify: signature/issuer mismatch"]++
					failByOwner[task.OwnerLabel]++
					mu.Unlock()
					continue
				}

				if !hdr.NextUpdate.IsZero() && hdr.NextUpdate.Before(buildTime) {
					expiredCRLs.Add(1)
				}

				isRoot := matched.RecordType == "Root Certificate"
				var localEntries []struct {
					key revKey
					rec entryRecord
				}
				var seenLocal uint64
				var hasKeyComp bool
				walkErr := hdr.WalkEntries(func(e CRLEntry) error {
					seenLocal++
					if e.Reason == crlReasonRemoveFromCRL || e.HasCertIssuer {
						return nil
					}
					k := revKey{spki: matched.SPKIHash, serial: string(e.Serial)}
					isInt := isRoot || knownIntermediates[k]
					if !isInt && e.Reason != crlReasonKeyCompromise {
						return nil
					}
					if !isInt && e.Reason == crlReasonKeyCompromise {
						hasKeyComp = true
					}
					localEntries = append(localEntries, struct {
						key revKey
						rec entryRecord
					}{
						key: k,
						rec: entryRecord{isIntermediate: isInt, revDate: e.RevocationDate},
					})
					return nil
				})
				if walkErr != nil {
					mu.Lock()
					failures = append(failures, fetchFailure{URL: task.URL, Owner: task.OwnerLabel, Stage: "walk", Reason: walkErr.Error()})
					failSummary["walk: "+walkErr.Error()]++
					failByOwner[task.OwnerLabel]++
					mu.Unlock()
					continue
				}

				verifiedCRLs.Add(1)
				totalSeen.Add(seenLocal)

				mu.Lock()
				for _, le := range localEntries {
					prev, exists := entries[le.key]
					if !exists {
						entries[le.key] = le.rec
					} else {
						// Preserve intermediate classification and keep latest revocation date.
						if le.rec.isIntermediate {
							prev.isIntermediate = true
						}
						if le.rec.revDate.After(prev.revDate) {
							prev.revDate = le.rec.revDate
						}
						entries[le.key] = prev
					}
				}
				if *saveSamplesFlag != "" && len(raw) > 200 && len(raw) < 16384 && seenLocal > 0 {
					if isRoot && savedRoot < 2 {
						savedRoot++
						saveSample(*saveSamplesFlag, fmt.Sprintf("root_%02d", savedRoot), task.URL, matched, raw)
					} else if !isRoot && hasKeyComp && savedLeaf < 2 {
						savedLeaf++
						saveSample(*saveSamplesFlag, fmt.Sprintf("leaf_%02d", savedLeaf), task.URL, matched, raw)
					}
				}
				mu.Unlock()
			}
		}()
	}
	for _, t := range tasks {
		taskCh <- t
	}
	close(taskCh)
	wg.Wait()

	// Classify entries and build age histogram for key-compromise leaves.
	var intKeys []revKey
	type leafItem struct {
		key     revKey
		revDate time.Time
	}
	var leafItems []leafItem
	ageHist := map[string]int{
		"<=30d":  0,
		"<=90d":  0,
		"<=180d": 0,
		"<=365d": 0,
		">365d":  0,
	}
	for k, rec := range entries {
		if rec.isIntermediate {
			intKeys = append(intKeys, k)
			continue
		}
		leafItems = append(leafItems, leafItem{key: k, revDate: rec.revDate})
		age := buildTime.Sub(rec.revDate)
		switch {
		case age <= 30*24*time.Hour:
			ageHist["<=30d"]++
		case age <= 90*24*time.Hour:
			ageHist["<=90d"]++
		case age <= 180*24*time.Hour:
			ageHist["<=180d"]++
		case age <= 365*24*time.Hour:
			ageHist["<=365d"]++
		default:
			ageHist[">365d"]++
		}
	}

	buildForCutoff := func(maxAgeDays uint16) (raw, gz []byte, keptLeaves int, err error) {
		selected := make([]revKey, 0, len(intKeys)+len(leafItems))
		selected = append(selected, intKeys...)
		cutoff := time.Time{}
		if maxAgeDays > 0 {
			cutoff = buildTime.AddDate(0, 0, -int(maxAgeDays))
		}
		for _, li := range leafItems {
			if maxAgeDays == 0 || !li.revDate.Before(cutoff) {
				selected = append(selected, li.key)
				keptLeaves++
			}
		}
		meta := listMeta{
			BuildDate:           buildDate,
			LeafMaxAgeDays:      maxAgeDays,
			IntermediateEntries: uint32(len(intKeys)),
			LeafEntries:         uint32(keptLeaves),
			SourceCAs:           uint32(len(tlsCAs)),
			SourceCRLs:          uint32(verifiedCRLs.Load()),
			FailedCRLs:          uint32(len(failures)),
		}
		comment := fmt.Sprintf("CCADB TLS revocation list (%s): %d intermediates, %d keyCompromise leaves",
			buildDate, len(intKeys), keptLeaves)
		if maxAgeDays > 0 {
			comment += fmt.Sprintf(" (last %d days)", maxAgeDays)
		}
		raw, gz, err = encodeRevList(meta, selected, comment)
		return raw, gz, keptLeaves, err
	}

	// Measure full list first.
	rawAll, gzAll, keptAll, err := buildForCutoff(0)
	if err != nil {
		fail(err)
	}
	fmt.Fprintf(os.Stderr, "crlgen: full list: %d intermediates + %d keyCompromise leaves = %d entries, %d B raw, %d B gzip\n",
		len(intKeys), keptAll, len(intKeys)+keptAll, len(rawAll), len(gzAll))

	chosenRaw, chosenGz := rawAll, gzAll
	chosenLeaves := keptAll
	var chosenAge uint16

	if *leafAgeFlag > 0 {
		chosenAge = uint16(*leafAgeFlag)
		chosenRaw, chosenGz, chosenLeaves, err = buildForCutoff(chosenAge)
		if err != nil {
			fail(err)
		}
	} else if *maxBytesFlag > 0 && len(gzAll) > *maxBytesFlag {
		// Keep all intermediates and find the largest leaf window (in days) that fits.
		for _, days := range []uint16{365, 270, 180, 120, 90, 60, 30, 14, 7, 3, 1} {
			r, g, kl, err := buildForCutoff(days)
			if err != nil {
				fail(err)
			}
			fmt.Fprintf(os.Stderr, "crlgen: trial cutoff=%dd: %d leaves, %d B gzip\n", days, kl, len(g))
			chosenRaw, chosenGz, chosenLeaves, chosenAge = r, g, kl, days
			if len(g) <= *maxBytesFlag {
				break
			}
		}
	}

	if err := os.WriteFile(*outFlag, chosenGz, 0o644); err != nil {
		fail(err)
	}

	fmt.Fprintf(os.Stderr, "crlgen: wrote %s: %d entries (%d intermediates, %d leaves, leafMaxAgeDays=%d), %d B raw, %d B gzip, %d verified CRLs, %d failed\n",
		*outFlag, len(intKeys)+chosenLeaves, len(intKeys), chosenLeaves, chosenAge,
		len(chosenRaw), len(chosenGz), verifiedCRLs.Load(), len(failures))

	if *reportFlag != "" {
		sort.Slice(failures, func(i, j int) bool { return failures[i].URL < failures[j].URL })
		sample := failures
		if len(sample) > 50 {
			sample = sample[:50]
		}
		rep := genReport{
			BuildDate:           buildDate,
			SourceCAs:           len(tlsCAs),
			RootCAs:             rootCount,
			IntermediateCAs:     intCount,
			UniqueCRLURLs:       len(tasks),
			FullCRLURLs:         fullCount,
			PartitionedCRLURLs:  partCount,
			VerifiedCRLs:        int(verifiedCRLs.Load()),
			SkippedDeltaCRLs:    int(skippedDelta.Load()),
			SkippedIndirectCRLs: int(skippedIndirect.Load()),
			ExpiredCRLs:         int(expiredCRLs.Load()),
			FailedCRLs:          len(failures),
			FailureSummary:      failSummary,
			TotalCRLEntriesSeen: totalSeen.Load(),
			IntermediateRevoked: len(intKeys),
			LeafKeyCompAll:      keptAll,
			LeafKeyCompKept:     chosenLeaves,
			LeafMaxAgeDays:      chosenAge,
			LeafAgeHistogram:    ageHist,
			TotalOutputEntries:  len(intKeys) + chosenLeaves,
			RawBytes:            len(chosenRaw),
			GzipBytes:           len(chosenGz),
			AllLeavesGzipBytes:  len(gzAll),
			DurationSeconds:     time.Since(start).Seconds(),
			SampleFailures:      sample,
			FailuresByOwner:     failByOwner,
		}
		jb, err := json.MarshalIndent(rep, "", "  ")
		if err != nil {
			fail(err)
		}
		if err := os.WriteFile(*reportFlag, jb, 0o644); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "crlgen:", err)
	os.Exit(1)
}

func loadResource(client *http.Client, src string, limit int64) ([]byte, error) {
	if !strings.HasPrefix(src, "http://") && !strings.HasPrefix(src, "https://") {
		f, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		b, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return nil, err
		}
		if int64(len(b)) > limit {
			return nil, fmt.Errorf("%s exceeds %d bytes", src, limit)
		}
		return b, nil
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, src, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %s", resp.Status)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", src, limit)
	}
	return b, nil
}

func loadPEMs(client *http.Client, pemDir, pemURLTmpl string, decades []int) (map[string]*x509.Certificate, error) {
	certs := make(map[string]*x509.Certificate)
	for _, d := range decades {
		var src string
		if pemDir != "" {
			src = filepath.Join(pemDir, fmt.Sprintf("pems_%d.csv", d))
		} else {
			src = fmt.Sprintf(pemURLTmpl, d)
		}
		data, err := loadResource(client, src, maxCSVBytes)
		if err != nil {
			return nil, fmt.Errorf("decade %d: %w", d, err)
		}
		data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
		r := csv.NewReader(bytes.NewReader(data))
		r.FieldsPerRecord = -1
		header, err := r.Read()
		if err != nil {
			return nil, fmt.Errorf("decade %d header: %w", d, err)
		}
		fpIdx, pemIdx := -1, -1
		for i, col := range header {
			switch strings.TrimSpace(col) {
			case "SHA-256 Fingerprint":
				fpIdx = i
			case "X.509 Certificate (PEM)":
				pemIdx = i
			}
		}
		if fpIdx < 0 || pemIdx < 0 {
			return nil, fmt.Errorf("decade %d: missing expected columns in %v", d, header)
		}
		for {
			rec, err := r.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return nil, fmt.Errorf("decade %d read: %w", d, err)
			}
			if fpIdx >= len(rec) || pemIdx >= len(rec) {
				continue
			}
			fp := strings.ToUpper(strings.TrimSpace(rec[fpIdx]))
			blk, _ := pem.Decode([]byte(rec[pemIdx]))
			if blk == nil || blk.Type != "CERTIFICATE" {
				continue
			}
			c, err := x509.ParseCertificate(blk.Bytes)
			if err != nil {
				continue
			}
			sum := sha256.Sum256(c.Raw)
			if strings.ToUpper(hex.EncodeToString(sum[:])) != fp {
				continue
			}
			certs[fp] = c
		}
	}
	return certs, nil
}

func parseCCADB(v5Bytes []byte, pems map[string]*x509.Certificate, buildDate string) (all []*caRecord, tls []*caRecord, knownIntermediates map[revKey]bool, err error) {
	v5Bytes = bytes.TrimPrefix(v5Bytes, []byte{0xEF, 0xBB, 0xBF})
	r := csv.NewReader(bytes.NewReader(v5Bytes))
	r.FieldsPerRecord = -1
	header, err := r.Read()
	if err != nil {
		return nil, nil, nil, err
	}
	idx := make(map[string]int, len(header))
	for i, h := range header {
		idx[strings.TrimSpace(h)] = i
	}
	get := func(rec []string, col string) string {
		i, ok := idx[col]
		if !ok || i >= len(rec) {
			return ""
		}
		return strings.TrimSpace(rec[i])
	}

	buildDot := strings.ReplaceAll(buildDate, "-", ".")
	byFP := make(map[string]*caRecord)

	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, nil, err
		}
		fp := strings.ToUpper(get(rec, "SHA-256 Fingerprint"))
		if fp == "" {
			continue
		}
		ca := &caRecord{
			Owner:      get(rec, "CA Owner"),
			Name:       get(rec, "Certificate Name"),
			RecordType: get(rec, "Certificate Record Type"),
			FP:         fp,
			ParentFP:   strings.ToUpper(get(rec, "Parent SHA-256 Fingerprint")),
			ValidFrom:  get(rec, "Valid From (GMT)"),
			ValidTo:    get(rec, "Valid To (GMT)"),
			RevStatus:  get(rec, "Revocation Status"),
			TLSCapable: get(rec, "TLS Capable") == "True" || strings.Contains(get(rec, "Derived Trust Bits"), "Server Authentication"),
			FullCRLs:   parseJSONURLArray(get(rec, "JSON Array of All Full CRL URLs")),
			PartCRLs:   parseJSONURLArray(get(rec, "JSON Array of Partitioned CRLs")),
		}
		if c, ok := pems[fp]; ok {
			ca.Cert = c
			ca.SPKIHash = sha256.Sum256(c.RawSubjectPublicKeyInfo)
		}
		all = append(all, ca)
		if _, dup := byFP[fp]; !dup {
			byFP[fp] = ca
		}

		if ca.TLSCapable && ca.Cert != nil &&
			ca.RevStatus != "Revoked" && ca.RevStatus != "Parent Cert Revoked" &&
			(ca.ValidTo == "" || ca.ValidTo >= buildDot) &&
			(len(ca.FullCRLs) > 0 || len(ca.PartCRLs) > 0) {
			tls = append(tls, ca)
		}
	}

	// Build the set of all known intermediate (parentSPKI, serial) keys so
	// subordinate intermediates revoked on an intermediate CA's CRL are
	// kept regardless of reasonCode.
	knownIntermediates = make(map[revKey]bool)
	for _, ca := range all {
		if ca.RecordType != "Intermediate Certificate" || ca.Cert == nil {
			continue
		}
		parent := byFP[ca.ParentFP]
		if parent == nil || parent.Cert == nil {
			continue
		}
		serial := canonicalBigSerial(ca.Cert.SerialNumber)
		if serial == "" {
			continue
		}
		knownIntermediates[revKey{spki: parent.SPKIHash, serial: serial}] = true
	}
	return all, tls, knownIntermediates, nil
}

func canonicalBigSerial(s *big.Int) string {
	if s == nil || s.Sign() < 0 {
		return ""
	}
	if s.Sign() == 0 {
		return "\x00"
	}
	b := s.Bytes()
	if len(b) > maxRevSerialLen {
		return ""
	}
	return string(b)
}

func parseJSONURLArray(raw string) []string {
	if raw == "" {
		return nil
	}
	var arr []string
	if err := json.Unmarshal([]byte(raw), &arr); err != nil {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, u := range arr {
		u = strings.TrimSpace(u)
		pu, err := url.Parse(u)
		if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
			continue
		}
		out = append(out, u)
	}
	return out
}

func buildCRLTasks(tlsCAs []*caRecord) (tasks []crlTask, fullCount, partCount int) {
	byURL := make(map[string]*crlTask)
	add := func(u string, isPart bool, ca *caRecord) {
		pu, err := url.Parse(u)
		if err != nil || pu.Host == "" {
			return
		}
		t, ok := byURL[u]
		if !ok {
			t = &crlTask{URL: u, Host: strings.ToLower(pu.Hostname()), IsPart: isPart, OwnerLabel: ca.Owner}
			byURL[u] = t
			if isPart {
				partCount++
			} else {
				fullCount++
			}
		} else if !isPart {
			t.IsPart = false
		}
		// Deduplicate candidate issuers by SPKI hash, preferring Root Certificate
		// when a root and a cross-signed intermediate share the same key.
		for i, existing := range t.Issuers {
			if existing.SPKIHash == ca.SPKIHash {
				if ca.RecordType == "Root Certificate" && existing.RecordType != "Root Certificate" {
					t.Issuers[i] = ca
				}
				return
			}
		}
		t.Issuers = append(t.Issuers, ca)
	}
	for _, ca := range tlsCAs {
		for _, u := range ca.FullCRLs {
			add(u, false, ca)
		}
		for _, u := range ca.PartCRLs {
			add(u, true, ca)
		}
	}
	tasks = make([]crlTask, 0, len(byURL))
	for _, t := range byURL {
		tasks = append(tasks, *t)
	}
	// Interleave hosts deterministically so workers spread load across CAs
	// instead of hitting one host with 10,000 consecutive requests.
	byHost := make(map[string][]crlTask)
	var hosts []string
	for _, t := range tasks {
		if _, ok := byHost[t.Host]; !ok {
			hosts = append(hosts, t.Host)
		}
		byHost[t.Host] = append(byHost[t.Host], t)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		sort.Slice(byHost[h], func(i, j int) bool { return byHost[h][i].URL < byHost[h][j].URL })
	}
	out := make([]crlTask, 0, len(tasks))
	for len(hosts) > 0 {
		nextHosts := hosts[:0]
		for _, h := range hosts {
			q := byHost[h]
			out = append(out, q[0])
			if len(q) > 1 {
				byHost[h] = q[1:]
				nextHosts = append(nextHosts, h)
			}
		}
		hosts = nextHosts
	}
	return out, fullCount, partCount
}

func fetchWithRetry(client *http.Client, rawURL string, retries int) ([]byte, string, error) {
	var lastErr error
	for attempt := 0; attempt <= retries; attempt++ {
		if attempt > 0 {
			backoff := time.Duration(1<<uint(attempt-1)) * 500 * time.Millisecond
			time.Sleep(backoff)
		}
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, rawURL, nil)
		if err != nil {
			return nil, "request", err
		}
		req.Header.Set("User-Agent", userAgent)
		resp, err := client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		b, readErr := io.ReadAll(io.LimitReader(resp.Body, maxCRLBytes+1))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			lastErr = fmt.Errorf("HTTP %d", resp.StatusCode)
			if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
				continue
			}
			return nil, "http", lastErr
		}
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if len(b) > maxCRLBytes {
			return nil, "size", errCRLTooLarge
		}
		return b, "", nil
	}
	return nil, "fetch", lastErr
}

func classifyErr(err error) string {
	s := err.Error()
	switch {
	case strings.Contains(s, "Client.Timeout"), strings.Contains(s, "timeout"):
		return "timeout"
	case strings.Contains(s, "no such host"):
		return "dns-nxdomain"
	case strings.Contains(s, "connection refused"):
		return "conn-refused"
	case strings.Contains(s, "connection reset"):
		return "conn-reset"
	case strings.HasPrefix(s, "HTTP "):
		return s
	case strings.Contains(s, "EOF"):
		return "eof"
	default:
		if len(s) > 48 {
			return s[:48]
		}
		return s
	}
}

func saveSample(dir, base, crlURL string, ca *caRecord, rawCRL []byte) {
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, base+".crl"), rawCRL, 0o644)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Cert.Raw})
	_ = os.WriteFile(filepath.Join(dir, base+"_issuer.pem"), certPEM, 0o644)
	info := fmt.Sprintf("url: %s\nowner: %s\nname: %s\nrecord_type: %s\nissuer_sha256: %s\n",
		crlURL, ca.Owner, ca.Name, ca.RecordType, ca.FP)
	_ = os.WriteFile(filepath.Join(dir, base+".txt"), []byte(info), 0o644)
}
