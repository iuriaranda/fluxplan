FROM alpine/git:2.56.1@sha256:9715cfe170c5ace9f686bf65e325bca30296b8ad7ba20a910e4db2df17a224d5
COPY fluxplan flate /usr/local/bin/
COPY LICENSE NOTICE /usr/share/licenses/flate/
COPY fluxplan.LICENSE /usr/share/licenses/fluxplan/LICENSE
ENTRYPOINT ["fluxplan"]
