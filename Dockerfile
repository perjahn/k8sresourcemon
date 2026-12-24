FROM golang:1.27-alpine AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /k8sresourcemon .

FROM scratch
COPY --from=build /k8sresourcemon /k8sresourcemon
USER 65532:65532
ENTRYPOINT ["/k8sresourcemon"]
