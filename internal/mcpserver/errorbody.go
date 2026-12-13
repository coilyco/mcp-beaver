package mcpserver

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

// upstreamStatus matches the head of umbra's refused-call error, up to the body:
// "GET https://host/path -> 404 Not Found: ".
var upstreamStatus = regexp.MustCompile(`-> [1-5]\d\d [^:\n]*: `)

// maxErrorBodyBytes is what a caller keeps of a refused call's non-JSON body.
const maxErrorBodyBytes = 300

// shortenErrorBody cuts a long non-JSON upstream body, such as an HTML error page,
// and keeps the method, URL and status. A JSON body is the API's own explanation
// and is left whole. See docs/refusals.md.
func shortenErrorBody(msg string) string {
	at := upstreamStatus.FindStringIndex(msg)
	if at == nil {
		return msg
	}
	body := msg[at[1]:]
	if len(body) <= maxErrorBodyBytes || json.Valid([]byte(strings.TrimSpace(body))) {
		return msg
	}
	kept := maxErrorBodyBytes
	for kept > 0 && !utf8.RuneStart(body[kept]) {
		kept--
	}
	return fmt.Sprintf("%s%s [%d more bytes of non-JSON body cut]", msg[:at[1]], body[:kept], len(body)-kept)
}
