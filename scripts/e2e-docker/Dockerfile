# A Docker server of its own with Go inside, for run.sh.
ARG GO_VERSION
FROM golang:${GO_VERSION}-alpine AS go
FROM docker:29-dind
RUN apk add --no-cache bash curl git grep tar
COPY --from=go /usr/local/go /usr/local/go
ENV PATH=/usr/local/go/bin:$PATH CGO_ENABLED=0 GOTOOLCHAIN=local GOFLAGS=-buildvcs=false
