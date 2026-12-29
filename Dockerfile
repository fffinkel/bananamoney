FROM golang:1.27 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bananamoney .

# No shell or package manager; runs as user 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /bananamoney /bananamoney
ENV BANANAMONEY_DB=/data/bananamoney.db
EXPOSE 8080
ENTRYPOINT ["/bananamoney"]
