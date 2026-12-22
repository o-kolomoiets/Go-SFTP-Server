# The images of the benchmarks (ROADMAP §8.6, docs/benchmarks.md), built by
# test/bench/run.sh through compose.yaml. Every image starts from the same
# Debian, so that the OpenSSH and gosftpd servers differ only in the server;
# the OpenSSH server and client are Debian's.
FROM debian:13@sha256:3cda3ca472ce45507a5109c6a3907093e24d9ae67d55954c9a07a45665dafba2 AS base
# The account both servers serve; "*" leaves it without a password but not
# locked, which sshd without PAM would refuse.
RUN useradd --uid 1000 --user-group --no-create-home --shell /usr/sbin/nologin bench \
	&& usermod --password '*' bench

# OpenSSH's internal-sftp, chrooted, as ROADMAP §8.6 asks.
FROM base AS openssh
RUN apt-get update \
	&& apt-get install -y --no-install-recommends openssh-server \
	&& rm -rf /var/lib/apt/lists/* /etc/ssh/ssh_host_* \
	&& ssh-keygen -q -t ed25519 -N '' -f /etc/ssh/ssh_host_ed25519_key \
	&& mkdir -p /run/sshd /srv/sftp/data
COPY sshd_config /etc/ssh/sshd_config
# sshd wants the authorized keys owned by root or the user, which a file
# mounted from the host is not.
CMD ["sh", "-c", "install -m 0644 /keys/id_ed25519.pub /etc/ssh/bench_authorized_keys && exec /usr/sbin/sshd -D -e"]

# gosftpd as test/bench/run.sh built it, from the build context "bin".
FROM base AS gosftpd
COPY --from=bin gosftpd /usr/bin/gosftpd
COPY gosftpd.toml /etc/gosftpd/config.toml
USER bench
# gosftpd, as sshd, wants the authorized keys owned by root or by its own
# user, which a file mounted from the host is not where the host user is
# another (uid 1001 on GitHub's runners).
CMD ["sh", "-c", "install -m 0644 /keys/id_ed25519.pub /var/lib/gosftpd/authorized_keys && exec /usr/bin/gosftpd serve --config /etc/gosftpd/config.toml"]

FROM base AS client
RUN apt-get update \
	&& apt-get install -y --no-install-recommends openssh-client \
	&& rm -rf /var/lib/apt/lists/*
COPY client.sh /usr/local/bin/bench-client
CMD ["sleep", "infinity"]

# Shares the PID namespace of one server and samples its memory, so that
# the sampling does not count as the server's CPU time.
FROM base AS memory
COPY memory.sh /usr/local/bin/bench-memory
