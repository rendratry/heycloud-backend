FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN mkdir -p /out/uploads
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/server ./cmd/server

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/server /server
# A volume mounted here takes over the owner of the folder.
COPY --from=build --chown=nonroot:nonroot /out/uploads /data/uploads
ENV UPLOAD_DIR=/data/uploads
EXPOSE 3039
ENTRYPOINT ["/server"]
