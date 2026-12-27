//go:build js && wasm

// Command pull-wasm is the browser half of the directory pages: `pull`'s
// anonymous path compiled to WebAssembly, behind one global function.
//
//	mcpBeaverPull(target, scope) -> Promise<Report as JSON text>
//
// target is a registry name or an https endpoint, scope is read-only,
// read-write, or all. The promise rejects with the reason a pull failed, and
// the page keeps its dated snapshot when it does (docs/directory.md).
package main

import (
	"context"
	"encoding/json"
	"net/http"
	"syscall/js"
	"time"

	"github.com/coilyco/mcp-beaver/internal/pullcore"
)

// pullDeadline bounds one pull, handshake and list together.
const pullDeadline = 25 * time.Second

func main() {
	js.Global().Set("mcpBeaverPull", js.FuncOf(func(_ js.Value, args []js.Value) any {
		target, scope := "", ""
		if len(args) > 0 {
			target = args[0].String()
		}
		if len(args) > 1 && !args[1].IsUndefined() {
			scope = args[1].String()
		}
		return promise(func() (string, error) { return pull(target, scope) })
	}))
	// A Go wasm program exits when main returns, which would unregister the
	// function above, so main parks for the life of the page.
	select {}
}

func pull(target, scopeFlag string) (string, error) {
	scope, err := pullcore.ParseScope(scopeFlag)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), pullDeadline)
	defer cancel()
	report, err := pullcore.Fetch(ctx, target, scope, "", &http.Client{Timeout: pullDeadline}, "wasm", time.Now())
	if err != nil {
		return "", err
	}
	out, err := json.Marshal(report)
	return string(out), err
}

// promise runs fn on its own goroutine. A blocking network call made from the
// callback itself would wait on the event loop that has to deliver the answer.
func promise(fn func() (string, error)) any {
	handler := js.FuncOf(func(_ js.Value, args []js.Value) any {
		resolve, reject := args[0], args[1]
		go func() {
			text, err := fn()
			if err != nil {
				reject.Invoke(js.Global().Get("Error").New(err.Error()))
				return
			}
			resolve.Invoke(text)
		}()
		return nil
	})
	return js.Global().Get("Promise").New(handler)
}
