package mcpserver

// Version is what this binary was built from, stamped with -X: the tag in a
// release build, the source sha in the image, "dev" anywhere else.
//
// One stamp target for the whole runtime: the `version` command prints it and
// every MCP handshake advertises it, so a host reading serverInfo and an
// operator reading the CLI never disagree about which build is running.
var Version = "dev"
