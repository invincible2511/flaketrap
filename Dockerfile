FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab

# GoReleaser (dockers_v2) puts each prebuilt binary at <os>/<arch>/flaketrap in the build context.
ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/flaketrap /flaketrap

LABEL org.opencontainers.image.title="flaketrap" \
      org.opencontainers.image.description="Finds flaky and broken tests in JUnit XML reports." \
      org.opencontainers.image.source="https://github.com/invincible2511/flaketrap" \
      org.opencontainers.image.licenses="Apache-2.0"

# Numeric form of distroless "nonroot" so kubelet can enforce runAsNonRoot.
USER 65532:65532
# The nonroot home is the only directory that user can write; mount a
# volume there to keep the database.
WORKDIR /home/nonroot
ENV FLAKETRAP_DB=/home/nonroot/flaketrap.db
EXPOSE 8080
ENTRYPOINT ["/flaketrap"]
CMD ["serve"]
