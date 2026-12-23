// Copyright 2018 Adam Tauber
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//      http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package colly

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"os"
	"path"
	"regexp"
	"strings"
	"sync"
	"time"

	"compress/gzip"

	"github.com/gobwas/glob"
)

type httpBackend struct {
	LimitRules []*LimitRule
	Client     *http.Client
	lock       *sync.RWMutex
}

type checkResponseHeadersFunc func(req *http.Request, statusCode int, header http.Header) bool
type checkRequestHeadersFunc func(req *http.Request) bool

// LimitRule provides connection restrictions for domains.
// Both DomainRegexp and DomainGlob can be used to specify
// the included domains patterns, but at least one is required.
// There can be two kind of limitations:
//   - Parallelism: Set limit for the number of concurrent requests to matching domains
//   - Delay: Wait specified amount of time between requests (parallelism is 1 in this case)
type LimitRule struct {
	// DomainRegexp is a regular expression to match against domains
	DomainRegexp string
	// DomainGlob is a glob pattern to match against domains
	DomainGlob string
	// Delay is the duration to wait before creating a new request to the matching domains
	Delay time.Duration
	// RandomDelay is the extra randomized duration to wait added to Delay before creating a new request
	RandomDelay time.Duration
	// Parallelism is the number of the maximum allowed concurrent requests of the matching domains
	Parallelism    int
	waitChan       chan bool
	compiledRegexp *regexp.Regexp
	compiledGlob   *glob.Pattern
	lock           sync.Mutex
}

// Init initializes the private members of LimitRule.
//
// Init is idempotent: once a LimitRule has been successfully initialized,
// subsequent calls are no-ops. This makes it safe to share a single
// *LimitRule across multiple Collectors via Collector.Limit — without this,
// the second Collector's Limit() call would (a) replace waitChan and
// orphan the first Collector's already-acquired slots, deadlocking its
// in-flight requests' defer <-r.waitChan, and (b) race with concurrent
// Match() reads of compiledRegexp / compiledGlob.
func (r *LimitRule) Init() error {
	r.lock.Lock()
	defer r.lock.Unlock()

	if r.waitChan != nil {
		return nil
	}
	hasPattern := false
	if r.DomainRegexp != "" {
		c, err := regexp.Compile(r.DomainRegexp)
		if err != nil {
			return err
		}
		r.compiledRegexp = c
		hasPattern = true
	}
	if r.DomainGlob != "" {
		c, err := glob.Compile(r.DomainGlob)
		if err != nil {
			return err
		}
		r.compiledGlob = c
		hasPattern = true
	}
	if !hasPattern {
		return ErrNoPattern
	}
	r.waitChan = make(chan bool, max(r.Parallelism, 1))
	return nil
}

// Clone returns a shallow copy of the LimitRule containing only its
// exported fields. Unexported state (waitChan, compiled patterns, lock)
// is left zero so the returned rule is independent of the original and
// must be re-initialized via Init before use.
func (r *LimitRule) Clone() *LimitRule {
	return &LimitRule{
		DomainRegexp: r.DomainRegexp,
		DomainGlob:   r.DomainGlob,
		Delay:        r.Delay,
		RandomDelay:  r.RandomDelay,
		Parallelism:  r.Parallelism,
	}
}

func (h *httpBackend) Init(jar http.CookieJar) {
	h.Client = &http.Client{
		Jar:     jar,
		Timeout: 10 * time.Second,
	}
	h.lock = &sync.RWMutex{}
}

// Match checks that the domain parameter triggers the rule
func (r *LimitRule) Match(domain string) bool {
	match := false
	if r.compiledRegexp != nil && r.compiledRegexp.MatchString(domain) {
		match = true
	}
	if r.compiledGlob != nil && r.compiledGlob.Match(domain) {
		match = true
	}
	return match
}

func (h *httpBackend) GetMatchingRule(domain string) *LimitRule {
	if h.LimitRules == nil {
		return nil
	}
	h.lock.RLock()
	defer h.lock.RUnlock()
	for _, r := range h.LimitRules {
		if r.Match(domain) {
			return r
		}
	}
	return nil
}

func (h *httpBackend) Cache(request *http.Request, bodySize int, checkRequestHeadersFunc checkRequestHeadersFunc, checkResponseHeadersFunc checkResponseHeadersFunc, cacheDir string, cacheExpiration time.Duration) (*Response, error) {
	if cacheDir == "" || request.Method != "GET" || request.Header.Get("Cache-Control") == "no-cache" {
		return h.Do(request, bodySize, checkRequestHeadersFunc, checkResponseHeadersFunc)
	}
	sum := sha1.Sum([]byte(request.URL.String()))
	hash := hex.EncodeToString(sum[:])
	dir := path.Join(cacheDir, hash[:2])
	filename := path.Join(dir, hash)

	if fileInfo, err := os.Stat(filename); err == nil && cacheExpiration > 0 {
		if time.Since(fileInfo.ModTime()) > cacheExpiration {
			_ = os.Remove(filename)
		}
	}

	if file, err := os.Open(filename); err == nil {
		resp := new(Response)
		derr := gob.NewDecoder(file).Decode(resp)
		file.Close()
		if derr == nil && resp.Headers != nil {
			checkResponseHeadersFunc(request, resp.StatusCode, *resp.Headers)
			if resp.StatusCode < 500 {
				return resp, nil
			}
		} else {
			// The cache file is corrupt or truncated (e.g. interrupted
			// write, disk full, external tampering). Remove it and fall
			// through to a live fetch instead of panicking.
			_ = os.Remove(filename)
		}
	}
	resp, err := h.Do(request, bodySize, checkRequestHeadersFunc, checkResponseHeadersFunc)
	if err != nil || resp.StatusCode >= 500 {
		return resp, err
	}
	if _, err := os.Stat(dir); err != nil {
		if err := os.MkdirAll(dir, 0750); err != nil {
			return resp, err
		}
	}
	file, err := os.Create(filename + "~")
	if err != nil {
		return resp, err
	}
	if err := gob.NewEncoder(file).Encode(resp); err != nil {
		file.Close()
		return resp, err
	}
	file.Close()
	return resp, os.Rename(filename+"~", filename)
}

func (h *httpBackend) Do(request *http.Request, bodySize int, checkRequestHeadersFunc checkRequestHeadersFunc, checkResponseHeadersFunc checkResponseHeadersFunc) (*Response, error) {
	r := h.GetMatchingRule(request.URL.Host)
	if r != nil {
		r.waitChan <- true
		defer func(r *LimitRule) {
			randomDelay := time.Duration(0)
			if r.RandomDelay != 0 {
				randomDelay = time.Duration(rand.Int63n(int64(r.RandomDelay)))
			}
			time.Sleep(r.Delay + randomDelay)
			<-r.waitChan
		}(r)
	}
	if !checkRequestHeadersFunc(request) {
		return nil, ErrAbortedBeforeRequest
	}
	res, err := h.Client.Do(request)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	finalRequest := request
	if res.Request != nil {
		finalRequest = res.Request
	}
	if !checkResponseHeadersFunc(finalRequest, res.StatusCode, res.Header) {
		// closing res.Body (see defer above) without reading it aborts
		// the download
		return nil, ErrAbortedAfterHeaders
	}

	var bodyReader io.Reader = res.Body
	var limitedReader *io.LimitedReader
	if bodySize > 0 {
		limitedReader = &io.LimitedReader{R: bodyReader, N: int64(bodySize)}
		bodyReader = limitedReader
	}
	// decompressed records whether the body goes through a gzip reader, either
	// net/http's transparent one or the one set up below.
	decompressed := res.Uncompressed
	contentEncoding := strings.ToLower(res.Header.Get("Content-Encoding"))
	if !res.Uncompressed && (strings.Contains(contentEncoding, "gzip") || (contentEncoding == "" && strings.Contains(strings.ToLower(res.Header.Get("Content-Type")), "gzip")) || (strings.HasSuffix(strings.ToLower(finalRequest.URL.Path), ".xml.gz") && res.StatusCode >= 200 && res.StatusCode < 300)) {
		// Even if URL contains .xml.gz, it doesn't mean that we get gzip
		// compressed data back. We might get 404 error page instead,
		// for example. So check gzip magic bytes.
		bufReader := bufio.NewReader(bodyReader)
		bodyReader = bufReader
		magic, err := bufReader.Peek(2)
		switch err {
		case io.EOF:
			// less than 2 bytes, do nothing
		case nil:
			// gzip magic, as specified in RFC 1952
			if magic[0] == 0x1f && magic[1] == 0x8b {
				bodyReader, err = gzip.NewReader(bufReader)
				if err != nil {
					return nil, err
				}
				defer bodyReader.(*gzip.Reader).Close()
				decompressed = true
			}
		default:
			return nil, err
		}
	}
	body, err := io.ReadAll(bodyReader)
	if err != nil {
		if !decompressed || len(body) == 0 || !errors.Is(err, io.ErrUnexpectedEOF) {
			return nil, err
		}
		// A gzip stream cut short by MaxBodySize is not a truncated
		// response, so it keeps the plain error. Using up the limit is not
		// enough to tell: the whole body may have been exactly that long.
		if limitedReader != nil && limitedReader.N <= 0 && !readerEnded(res.Body) {
			return nil, err
		}
		// Some servers end a gzip body early (see issue #511). Keep what
		// could be decompressed, but report the truncation so callers can
		// tell and the cache does not store a partial page.
		//
		// MaxBodySize counts compressed bytes when colly decompresses the
		// body itself, so the decoded part can be longer than the limit.
		// Callbacks get no more than MaxBodySize bytes of it.
		if bodySize > 0 && len(body) > bodySize {
			body = bytes.Clone(body[:bodySize])
		}
		return &Response{
			StatusCode: res.StatusCode,
			Body:       body,
			Headers:    &res.Header,
		}, ErrTruncatedBody
	}
	return &Response{
		StatusCode: res.StatusCode,
		Body:       body,
		Headers:    &res.Header,
	}, nil
}

// readerEnded reports whether r has nothing left to read.
func readerEnded(r io.Reader) bool {
	var b [1]byte
	n, err := io.ReadFull(r, b[:])
	return n == 0 && err == io.EOF
}

func (h *httpBackend) Limit(rule *LimitRule) error {
	h.lock.Lock()
	if h.LimitRules == nil {
		h.LimitRules = make([]*LimitRule, 0, 8)
	}
	h.LimitRules = append(h.LimitRules, rule)
	h.lock.Unlock()
	return rule.Init()
}

func (h *httpBackend) Limits(rules []*LimitRule) error {
	for _, r := range rules {
		if err := h.Limit(r); err != nil {
			return err
		}
	}
	return nil
}
