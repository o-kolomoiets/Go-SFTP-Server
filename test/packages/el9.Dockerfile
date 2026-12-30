# Rocky Linux 9 (EL9) with systemd as PID 1, for the CI job "packages"
# (test/packages/container.sh, ADR 0012). The image runs /sbin/init and
# has dnf; its systemd 252 knows Type=notify-reload (from 252-21).
FROM rockylinux/rockylinux:9-ubi-init@sha256:1b05109335cb9e32c2f72ee55040d4c4a42673193eaa6e5c8bb133e5fb4f52ee
