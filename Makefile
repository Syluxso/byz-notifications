.PHONY: build test test-e2e vet clean

BINARY := byz-notifications

build:
	CGO_ENABLED=0 go build -o $(BINARY) .

test:
	go test -race ./...

test-e2e:
	go test -race -v ./...

vet:
	go vet ./...

clean:
	rm -f $(BINARY) coverage.out
