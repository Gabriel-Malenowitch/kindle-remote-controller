#!/bin/sh
# Gancho de boot: o bridge do hotfix roda este arquivo em TODO boot, como root.
# Sobe o supervisor do painel em segundo plano e sai na hora.
# Para desativar o painel: crie o arquivo D:\painel\DESLIGADO e reinicie.
[ -f /mnt/us/painel/DESLIGADO ] && exit 0
[ -f /mnt/us/painel/boot.sh ] || exit 0
cp /mnt/us/painel/boot.sh /tmp/painel-boot.sh
cd /
if command -v setsid >/dev/null 2>&1; then
  setsid sh /tmp/painel-boot.sh </dev/null >/dev/null 2>&1 &
else
  nohup sh /tmp/painel-boot.sh </dev/null >/dev/null 2>&1 &
fi
exit 0
