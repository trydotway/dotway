# Builds the Agent of the Linux .deb: with the PipeWire reader for GNOME on
# Wayland, against the oldest Ubuntu that the package runs on. The release
# builder brings the Go toolchain and the modules; nothing is installed on the
# build host.
FROM ubuntu:22.04@sha256:f8094bc50f643efc04935a4bc01e4050c7e117cfaefc6653c8215aa876f7762f
RUN apt-get update && apt-get install -y --no-install-recommends gcc libc6-dev pkg-config libpipewire-0.3-dev \
 && rm -rf /var/lib/apt/lists/*
