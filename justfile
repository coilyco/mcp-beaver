# Per-repo task manifest. Run `just` (or `just --list`) to see every verb.
#
# Recipes take trailing arguments directly: `just <verb> a b`.
#
# One line of comment per recipe on purpose: just reads only the LAST comment
# line above a recipe, so a wrapped description silently truncates to its tail.

set positional-arguments

# Default target: list every available recipe.
default:
    @just --list --unsorted

# Build all Go packages.
build *ARGS:
    @bash scripts/ward-command.sh build "$@"

# Run the Go test suite.
test *ARGS:
    @bash scripts/ward-command.sh test "$@"

# Run go vet across the tree.
vet *ARGS:
    @bash scripts/ward-command.sh vet "$@"

# Reconcile Go module dependencies.
tidy *ARGS:
    @bash scripts/ward-command.sh tidy "$@"

# Format the Go source tree.
fmt *ARGS:
    @bash scripts/ward-command.sh fmt "$@"

# Build the generic mcp-beaver runtime image locally.
image-build *ARGS:
    @docker build -t mcp-beaver:local . "$@"

# Validate the trusted GHCR publisher shell contract.
check-publish *ARGS:
    @bash -n scripts/publish-image.sh "$@"

# Pin umbra and reconcile Go module dependencies. Pass an optional version after `--`.
pin-umbra *ARGS:
    @bash scripts/ward-command.sh pin-umbra "$@"

# Serve the skillsmp example spec on localhost:18080 for local MCP handshake checks.
serve-example *ARGS:
    @bash scripts/ward-command.sh serve-example "$@"

# Lint every committed example guardfile, so a shipped reference cannot rot.
lint-examples *ARGS:
    @bash scripts/ward-command.sh lint-examples "$@"

# Call the public example against its real upstream. Scheduled in CI, not a gate.
live-example:
    sh scripts/live-example.sh

# Build the GoReleaser artifacts into dist/ without tagging or publishing.
release-snapshot:
    goreleaser release --snapshot --clean

# Decide whether one validated revision should publish a release.
release-impact *ARGS:
    @sh scripts/release-impact.sh "$@"

# Sweep the MCP registry into a directory of guardfiles and pages. Pass `-o <dir>` and any `directory` flag after `--`.
directory *ARGS:
    @bash scripts/ward-command.sh directory "$@"

# Build pull.wasm and wasm_exec.js into a directory `directory` wrote, so its pages hydrate live. Pass that directory as the one argument.
directory-wasm *ARGS:
    @bash scripts/ward-command.sh directory-wasm "$@"

# Probe the MCP registry live and rewrite scripts/registry-probe/probe.json. Pass a server count after `--`.
registry-probe *ARGS:
    @python3 scripts/registry-probe/probe.py "$@"

# Regenerate the prototype guardfiles from the committed probe, offline, then format them.
registry-guardfiles *ARGS:
    @python3 scripts/registry-probe/classify.py
    @python3 scripts/registry-probe/gen_kdl.py "$@"
    @kdlfmt format scripts/registry-probe/guardfiles/*.mcp.kdl

# Render the prototype directory pages from the committed probe into scripts/registry-probe/out/.
registry-render *ARGS:
    @python3 scripts/registry-probe/render.py
    @python3 scripts/registry-probe/render_all.py
    @python3 scripts/registry-probe/render_interactive.py
