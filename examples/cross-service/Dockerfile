# Build from the repository root:
#   docker build -f examples/cross-service/Dockerfile .
FROM golang:1.27@sha256:3e9fdd830830e9c6005d172aefd8a14aa1fd193c9975c6cb244b7810173f6d1a AS build
WORKDIR /src
COPY . .
WORKDIR /src/examples/cross-service
RUN CGO_ENABLED=0 go build -trimpath -o /cross-service .

FROM gcr.io/distroless/static-debian12@sha256:d75cdd72874d4790092fcb1b058493ecf6bb5bf2b2b897045b00ff01d91843f2
COPY --from=build /cross-service /cross-service
USER 65532:65532
ENTRYPOINT ["/cross-service"]
