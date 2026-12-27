FROM alpine/git:2.56.1@sha256:6b1d697616ee661cada7b2eb3e46202087ccb6aa14cdee2b316b3cf0f2930d06
COPY fluxplan flate /usr/local/bin/
COPY LICENSE NOTICE /usr/share/licenses/flate/
COPY fluxplan.LICENSE /usr/share/licenses/fluxplan/LICENSE
ENTRYPOINT ["fluxplan"]
