//go:build !(js && wasm)

// Command pull-wasm builds only for GOOS=js GOARCH=wasm (`just directory-wasm`).
package main

func main() { println("pull-wasm builds for GOOS=js GOARCH=wasm only") }
