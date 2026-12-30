# 中継用 Asterisk（中継モード）
# MikoPBX に内線として常時登録し、iPhone の登録先になる。呼制御は myvoip-server が ARI で行う。
#
# Asterisk は公式のソースからビルドする。版はこの2行で固定する。
# 更新するときは、版と、その版の SHA-256 を書き換えてビルドし直す（手順は README の「Asterisk の更新」）。
#   SHA-256: https://downloads.asterisk.org/pub/telephony/asterisk/releases/asterisk-<版>.sha256
ARG ASTERISK_VERSION=22.12.0
ARG ASTERISK_SHA256=f8b2ba98aac6c4ff3376bc0a2868bea6ed577ca684efb7ec739ae6e8ce6e35e2
ARG ASTERISK_BASE_URL=https://downloads.asterisk.org/pub/telephony/asterisk/releases

FROM ubuntu:24.04 AS build
ARG ASTERISK_VERSION
ARG ASTERISK_SHA256
ARG ASTERISK_BASE_URL

RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      build-essential pkg-config wget ca-certificates bzip2 patch \
      libedit-dev uuid-dev libxml2-dev libsqlite3-dev libssl-dev libjansson-dev libsrtp2-dev libcap-dev \
 && rm -rf /var/lib/apt/lists/*

WORKDIR /usr/src
RUN wget -q "${ASTERISK_BASE_URL}/asterisk-${ASTERISK_VERSION}.tar.gz" \
 && echo "${ASTERISK_SHA256}  asterisk-${ASTERISK_VERSION}.tar.gz" | sha256sum -c - \
 && tar xzf "asterisk-${ASTERISK_VERSION}.tar.gz" \
 && mv "asterisk-${ASTERISK_VERSION}" asterisk

WORKDIR /usr/src/asterisk
# BUILD_NATIVE を切る：ビルドした機械の CPU 専用の命令を使わせない（別の機械で動かなくなるため）
# 音声は alaw・ulaw で入れる（通話の符号化と同じで、変換がいらない）
RUN ./configure --prefix=/usr --sysconfdir=/etc --localstatedir=/var --with-pjproject-bundled \
 && make menuselect.makeopts \
 && menuselect/menuselect \
      --disable BUILD_NATIVE \
      --disable CORE-SOUNDS-EN-GSM --enable CORE-SOUNDS-EN-ALAW --enable CORE-SOUNDS-EN-ULAW \
      --disable MOH-OPSOUND-WAV --enable MOH-OPSOUND-ALAW --enable MOH-OPSOUND-ULAW \
      menuselect.makeopts \
 && make -j"$(nproc)" \
 && make install DESTDIR=/out \
 && rm -rf /out/var/run /out/usr/include /out/usr/share/man

FROM ubuntu:24.04
ARG ASTERISK_VERSION
ARG ASTERISK_SHA256
ARG ASTERISK_BASE_URL

RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      libedit2 libuuid1 libxml2 libsqlite3-0 libssl3t64 libjansson4 libsrtp2-1 libcap2 \
      gettext-base ca-certificates \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd -r asterisk \
 && useradd -r -g asterisk -d /var/lib/asterisk -s /usr/sbin/nologin asterisk

COPY --from=build /out/ /
RUN mkdir -p /etc/asterisk /run/asterisk /var/log/asterisk /var/spool/asterisk /var/lib/asterisk

# 入手元の記録。entrypoint が Asterisk のグローバル変数に入れ、管理画面が ARI で読んで表示する
ENV MYVOIP_ASTERISK_SOURCE="${ASTERISK_BASE_URL}/asterisk-${ASTERISK_VERSION}.tar.gz" \
    MYVOIP_ASTERISK_SHA256="${ASTERISK_SHA256}"
LABEL org.opencontainers.image.version="${ASTERISK_VERSION}" \
      org.opencontainers.image.source="${ASTERISK_BASE_URL}/asterisk-${ASTERISK_VERSION}.tar.gz"

COPY templates/ /etc/myvoip-asterisk/templates/
COPY entrypoint.sh /usr/local/bin/myvoip-asterisk-entrypoint
RUN chmod 755 /usr/local/bin/myvoip-asterisk-entrypoint

HEALTHCHECK --interval=15s --timeout=5s --retries=3 CMD asterisk -rx "core show uptime" >/dev/null || exit 1
ENTRYPOINT ["/usr/local/bin/myvoip-asterisk-entrypoint"]
