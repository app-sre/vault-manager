# ============================================================================
# Stage 1: Builder - Compile the vault-manager binary
# ============================================================================
FROM registry.access.redhat.com/ubi9/go-toolset:1.27.5-1798007849@sha256:b330e355bcb9e53e7f9f0f37cab8d67367a7849a7138b6c840bd67840a733109 AS builder
COPY --chown=1001:0 . .
RUN make gobuild

# ============================================================================
# Stage 2: Production - Minimal runtime image (DEFAULT TARGET)
# ============================================================================
FROM registry.access.redhat.com/ubi9-minimal:9.9-1798010985@sha256:66d1fdeeb28ccb47a769750494fddba2b23ddbca7dc3958f67ede3ff1d501b3d AS production
RUN microdnf update -y && \
    microdnf install -y ca-certificates && \
    rm -rf /var/cache/yum

COPY --from=builder /opt/app-root/src/vault-manager /
COPY query.graphql /
ENTRYPOINT ["/vault-manager"]
LABEL konflux.additional-tags="1.0.0"

# ============================================================================
# Stage 3: Test - Full test environment with BATS and dependencies
# ============================================================================
FROM registry.access.redhat.com/ubi9/ubi:9.9-1798025677@sha256:2d21cd0f4df65ece0483d3c4469887d09070077ebef20efb9f3da67016718096 AS test

# Add Tini init system
ENV TINI_VERSION=v0.19.0
ADD https://github.com/krallin/tini/releases/download/${TINI_VERSION}/tini /tini
RUN chmod +x /tini

# Version pinning for reproducible builds
ENV BATS_VERSION="v1.11.1"
ENV VAULT_VERSION="1.14.10"

# Install test dependencies
RUN yum install -y \
    ca-certificates \
    git \
    jq \
    podman \
    python3-pip \
    unzip \
    wget && \
    yum clean all && \
    update-ca-trust extract

# Install BATS testing framework
RUN git clone --branch ${BATS_VERSION} --depth 1 https://github.com/bats-core/bats-core.git /tmp/bats-core && \
    /tmp/bats-core/install.sh /usr/local && \
    rm -rf /tmp/bats-core

# Install Vault CLI for integration testing
RUN wget -q https://releases.hashicorp.com/vault/${VAULT_VERSION}/vault_${VAULT_VERSION}_linux_amd64.zip && \
    unzip vault_${VAULT_VERSION}_linux_amd64.zip && \
    mv vault /usr/bin && \
    rm vault_${VAULT_VERSION}_linux_amd64.zip

# Install podman-compose
RUN pip3 install podman-compose

# Copy test suite
COPY tests/ /tests/

# Copy vault-manager binary from builder stage
COPY --from=builder /opt/app-root/src/vault-manager /bin/

WORKDIR /tests

ENTRYPOINT ["/tini", "--"]
CMD ["sh", "-c", "while true; do sleep 10; done"]
