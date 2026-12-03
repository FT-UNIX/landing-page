# The UNIX Club website as a container. Built from the folder `make image-context` prepares:
# the static program, the brand files and this file. No compiler or shell in the image.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --chown=nonroot:nonroot data/ /data/
COPY brand/ /brand/
COPY landing-page /landing-page
ENV UNIXCLUB_LISTEN=0.0.0.0:8080 \
    UNIXCLUB_DATA=/data \
    UNIXCLUB_BRAND_DIR=/brand
USER nonroot
EXPOSE 8080
ENTRYPOINT ["/landing-page"]
