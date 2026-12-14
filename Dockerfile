FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
LABEL org.opencontainers.image.source="https://github.com/librecosta/harvest"
ARG TARGETARCH
COPY --chmod=0555 bin/linux/${TARGETARCH}/harvest /harvest
COPY LICENSE /LICENSE
USER 65532:65532
EXPOSE 8080
STOPSIGNAL SIGTERM
HEALTHCHECK --interval=5s --timeout=3s --start-period=5s --retries=2 CMD ["/harvest", "healthcheck", "--config", "/etc/harvest/center.yaml"]
ENTRYPOINT ["/harvest"]
CMD ["serve", "--config", "/etc/harvest/center.yaml"]
