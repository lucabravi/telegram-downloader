// Package source ricava dai siti gli episodi da scaricare.
package source

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// UserAgent è quello inviato ai siti e ai server dei file.
const UserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/123.0.0.0 Safari/537.36"

// transport è sostituito nei test.
var transport http.RoundTripper

const maxPage = 16 << 20

// client tiene i cookie per la durata di una risoluzione.
type client struct{ http *http.Client }

func newClient() client {
	jar, _ := cookiejar.New(nil)
	return client{&http.Client{Timeout: 20 * time.Second, Jar: jar, Transport: transport}}
}

func (c client) text(ctx context.Context, address, referer string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return "", err
	}
	request.Header.Set("User-Agent", UserAgent)
	request.Header.Set("Accept", "text/html,application/json;q=0.9,*/*;q=0.8")
	request.Header.Set("Accept-Language", "it-IT,it;q=0.9,en;q=0.8")
	if referer != "" {
		request.Header.Set("Referer", referer)
	}
	response, err := c.http.Do(request)
	if failed, ok := errors.AsType[*url.Error](err); ok {
		// L'indirizzo può contenere un token: non deve finire nei messaggi.
		return "", fmt.Errorf("%s: %w", request.URL.Host, failed.Err)
	}
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s ha risposto %s", request.URL.Host, response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxPage))
	return string(body), err
}

func (c client) json(ctx context.Context, address string, target any) error {
	body, err := c.text(ctx, address, "")
	if err != nil {
		return err
	}
	if err := json.Unmarshal([]byte(body), target); err != nil {
		return fmt.Errorf("risposta non valida: %w", err)
	}
	return nil
}

// flexible è un valore che i siti danno a volte come numero e a volte come testo.
type flexible string

func (f *flexible) UnmarshalJSON(raw []byte) error {
	text := string(raw)
	if text == "null" {
		*f = ""
		return nil
	}
	if strings.HasPrefix(text, `"`) {
		if err := json.Unmarshal(raw, &text); err != nil {
			return err
		}
	}
	*f = flexible(strings.TrimSpace(text))
	return nil
}

func (f flexible) int() int64 {
	value, _ := strconv.ParseInt(string(f), 10, 64)
	return value
}

// compareNumbers ordina i numeri di episodio; quelli non numerici vanno in fondo.
func compareNumbers(a, b string) int {
	x, errX := strconv.ParseFloat(a, 64)
	y, errY := strconv.ParseFloat(b, 64)
	switch {
	case errX == nil && errY != nil:
		return -1
	case errX != nil && errY == nil:
		return 1
	case errX != nil || x == y:
		return strings.Compare(a, b)
	case x < y:
		return -1
	}
	return 1
}

// ExpiresBefore indica se un indirizzo con il parametro expires scade prima di un momento.
func ExpiresBefore(address string, moment time.Time) bool {
	parsed, err := url.Parse(address)
	if err != nil {
		return false
	}
	expires, err := strconv.ParseInt(parsed.Query().Get("expires"), 10, 64)
	return err == nil && time.Unix(expires, 0).Before(moment)
}
