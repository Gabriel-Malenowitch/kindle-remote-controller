#!/bin/sh
# Supervisor do painel. Chamado pelo /mnt/us/emergency.sh em todo boot (root).
# Roda de /tmp para nao segurar o /mnt/us aberto (senao o modo USB nao funciona).
for fd in 3 4 5 6 7 8 9; do eval "exec $fd>&-" 2>/dev/null; done
cd /
LOG=/tmp/painel.log
log() { echo "$(date '+%F %T') [boot] $*" >> "$LOG"; }

# uma instancia so
if [ -f /tmp/painel-boot.pid ] && kill -0 "$(cat /tmp/painel-boot.pid)" 2>/dev/null; then exit 0; fi
echo $$ > /tmp/painel-boot.pid
log "supervisor iniciado"

# trava atualizacao automatica da Amazon (ela apagaria o jailbreak e o painel)
if [ -f /usr/bin/otaupd ] || [ -f /usr/bin/otav3 ]; then
  mntroot rw
  [ -f /usr/bin/otaupd ] && mv /usr/bin/otaupd /usr/bin/otaupd.bck
  [ -f /usr/bin/otav3 ] && mv /usr/bin/otav3 /usr/bin/otav3.bck
  mntroot ro
  log "atualizacao OTA bloqueada"
fi

while :; do
  # pega o binario novo do /mnt/us (permite atualizar so copiando pelo USB)
  if [ -f /mnt/us/painel/painel ] && ! cmp -s /mnt/us/painel/painel /tmp/painel-bin 2>/dev/null; then
    cp /mnt/us/painel/painel /tmp/painel-bin.new && mv /tmp/painel-bin.new /tmp/painel-bin && chmod 755 /tmp/painel-bin && log "binario carregado"
  fi
  if [ -x /tmp/painel-bin ]; then
    /tmp/painel-bin </dev/null >> "$LOG" 2>&1
    log "painel saiu (codigo $?); reiniciando em 3 s"
  else
    log "binario ainda nao disponivel"
  fi
  if [ "$(wc -c < "$LOG")" -gt 1000000 ]; then tail -c 200000 "$LOG" > "$LOG.tmp" && mv "$LOG.tmp" "$LOG"; fi
  sleep 3
done
