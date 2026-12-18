FROM alpine/git:2.56.1@sha256:af4922c521d27bb75cb34e3c88c763134fec1d454a8e1f857a17558f5ea52fb1
COPY fluxplan flate /usr/local/bin/
COPY LICENSE NOTICE /usr/share/licenses/flate/
COPY fluxplan.LICENSE /usr/share/licenses/fluxplan/LICENSE
ENTRYPOINT ["fluxplan"]
