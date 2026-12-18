FROM debian:bookworm-slim
ARG TARGETARCH
ARG AWS_EMULATOR_VERSION=1.0.1299
ADD https://downloads.aws.com/aws-emulator/packages/aws-emulator/LTS/aws-emulator_${AWS_EMULATOR_VERSION}-1_${TARGETARCH}.deb /tmp/emulator.deb
RUN dpkg-deb -x /tmp/emulator.deb / && rm /tmp/emulator.deb
ENV HOME=/tmp EMULATOR_BIND_ADDRESS=0.0.0.0
USER 65534:65534
EXPOSE 9297
ENTRYPOINT ["/opt/aws-emulator/bin/aws-emulator", "--telemetry", "off"]
