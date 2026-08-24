BINARY := bifrost
PKG    := ./cmd/bifrost
BINDIR := bin

.PHONY: all build install test fmt fmt-check vet tidy clean

all: build

build:
	@mkdir -p $(BINDIR)
	go build -o $(BINDIR)/$(BINARY) $(PKG)

install:
	go install $(PKG)

test:
	go test ./...

fmt:
	gofmt -w .

# Reports what `fmt` would rewrite, and fails if there is anything. For CI,
# which must not edit the tree it is checking.
fmt-check:
	@files=$$(gofmt -l .); \
	if [ -n "$$files" ]; then \
		echo "gofmt needed:"; echo "$$files"; exit 1; \
	fi

vet:
	go vet ./...

tidy:
	go mod tidy

clean:
	rm -rf $(BINDIR)
