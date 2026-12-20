# mcp-beaver - the ONE generic runtime image. It carries no guardfile: the spec is
# mounted or COPYed in by the consumer (deploy#40 / mcp-beaver#8's chart) and named
# on the command line. The same binary drives every `.mcp.kdl`; only the spec
# varies. The image serves MCP over HTTP/SSE and never binds stdio.
#
#   docker build -t mcp-beaver .
#   docker run -p 8080:8080 -e SKILLSMP_API_KEY \
#     -v $PWD/examples/skillsmp.mcp.kdl:/spec/skillsmp.mcp.kdl \
#     mcp-beaver serve /spec/skillsmp.mcp.kdl --http :8080
#
# umbra is a public GitHub module. The build is a CI consequence of a landed commit,
# per docs/FEATURES.md - it holds no registry creds.
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=dev
RUN CGO_ENABLED=0 go build -trimpath \
    -ldflags "-X github.com/coilyco/mcp-beaver/internal/mcpserver.Version=${VERSION}" \
    -o /out/mcp-beaver ./cmd/mcp-beaver
RUN CGO_ENABLED=0 go build -trimpath -o /out/redis-mcp ./cmd/redis-mcp

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/mcp-beaver /usr/local/bin/mcp-beaver
# The Redis sidecar, run by overriding the entrypoint (docs/chart.md).
COPY --from=build /out/redis-mcp /usr/local/bin/redis-mcp
# Baked-in worked example; a real deployment mounts its own /spec/<name>.mcp.kdl.
COPY examples /spec/examples
EXPOSE 8080
ENTRYPOINT ["mcp-beaver"]
CMD ["serve", "/spec/examples/github-issues.mcp.kdl", "--http", ":8080"]
