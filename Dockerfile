ARG ALPINE_IMAGE

FROM $ALPINE_IMAGE AS baselayout

# Pull in packages
RUN mkdir -p -- /opt/stage/etc/apk \
  && cp -a /etc/apk/repositories /etc/apk/keys /opt/stage/etc/apk \
  && apk add --no-interactive --root /opt/stage --initdb \
    alpine-release \
    busybox \
    ca-certificates-bundle \
    iptables \
    musl-utils \
    tini \
  && rm -r /opt/stage/etc/apk/repositories /opt/stage/var/cache

# Create baselayout
RUN install -d -m 1777 /opt/stage/tmp \
  && install -d -m 0700 /opt/stage/root \
  && install -d -m 0755 /opt/stage/run \
  && ln -s ../run /opt/stage/var/run \
  && printf '%s\n' \
    'root:x:0:0:root:/root:/bin/sh' \
    'etcd:x:100:65533::/var/lib/k0s:/sbin/nologin' \
    'kube-apiserver:x:101:65533::/var/lib/k0s:/sbin/nologin' \
    'kube-scheduler:x:102:65533::/var/lib/k0s:/sbin/nologin' \
    'konnectivity-server:x:103:65533::/var/lib/k0s:/sbin/nologin' \
    'nobody:x:65534:65534:nobody:/:/sbin/nologin' \
    >/opt/stage/etc/passwd \
  && printf '%s\n' \
    'root:x:0:root' \
    'nogroup:x:65533:etcd,kube-apiserver,kube-scheduler,konnectivity-server' \
    'nobody:x:65534:' \
    >/opt/stage/etc/group


FROM scratch
ARG TARGETARCH

COPY --from=baselayout /opt/stage /

ENV PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin \
  KUBECONFIG=/var/lib/k0s/pki/admin.conf

ADD docker-entrypoint.sh /entrypoint.sh
ADD ./k0s-${TARGETARCH}/k0s /usr/local/bin/k0s

ENTRYPOINT ["/sbin/tini", "--", "/entrypoint.sh" ]

# Start CMD
CMD ["k0s", "controller", "--enable-worker"]
# End CMD
