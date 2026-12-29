FROM mcr.microsoft.com/devcontainers/go:1.27

# The image sets GOTOOLCHAIN=local and can lag behind the patch release in go.mod
ENV GOTOOLCHAIN=auto

# Install additional tools
RUN apt-get update && export DEBIAN_FRONTEND=noninteractive \
    && apt-get -y install sqlite3 \
    && apt-get clean -y && rm -rf /var/lib/apt/lists/*

# Install Go tools. This runs as root, so give /go back to vscode. Group write
# keeps access when the devcontainer CLI remaps the vscode UID on Linux hosts.
RUN go install golang.org/x/tools/cmd/godoc@latest \
    && go install github.com/golang/mock/mockgen@v1.6.0 \
    && go install github.com/swaggo/swag/cmd/swag@latest \
    && go install github.com/go-delve/delve/cmd/dlv@latest \
    && chown -R vscode:golang /go \
    && chmod -R g+w /go
