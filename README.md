# kindle-remote-controller

Transforma um Kindle com jailbreak num painel e-ink controlado pela rede. Um servidor roda **dentro do Kindle** e controla a tela. Você manda texto ou imagem pela API HTTP,
de qualquer máquina da rede.

- Endereço: `http://<ip-do-kindle>:8080`. O IP aparece no rodapé da tela e em `/api/status`.
  **Reserve o IP do Kindle no roteador** (DHCP fixo) pra ele não mudar.
- Abrindo esse endereço no navegador, aparece uma página de controle (texto, imagem, rotação, luz…).
- O painel liga sozinho em todo boot, inclusive depois de a bateria morrer e ele ser carregado de novo.

## API

As respostas vêm em JSON, `{"ok": true}` ou `{"ok": false, "error": "..."}`. CORS liberado: dá pra chamar
de qualquer página web.

| Método | Rota | Corpo | O que faz |
|---|---|---|---|
| GET | `/` | — | página de controle |
| GET | `/api/status` | — | bateria, carregando, IP, luz, rotação, estado atual |
| GET | `/api/screen.png` | — | o PNG que está na tela agora |
| GET | `/api/log` | — | últimas 300 linhas de log |
| POST | `/api/text` | texto puro **ou** JSON (abaixo) | mostra texto |
| POST | `/api/image` | bytes PNG/JPEG/GIF **ou** formulário com campo `file` | mostra imagem (ajusta à tela) |
| POST | `/api/rotation` | `{"rotation": 0\|90\|180\|270}` | gira a tela (90 = deitada, girada no sentido horário) |
| POST | `/api/light` | `{"light": 0..24}` | luz frontal (0 = apagada). `-1` = não mexer |
| POST | `/api/footer` | `{"footer": true\|false}` | rodapé com IP, bateria e hora |
| POST | `/api/settings` | qualquer combinação dos campos acima + `full_every`, `source_url`, `source_interval` | tudo de uma vez |
| POST | `/api/source` | `{"source_url": "http://...", "source_interval": 5}` | modo puxar (veja abaixo). `""` desliga |
| POST | `/api/refresh` | — | refresh completo (limpa fantasma do e-ink) |
| POST | `/api/clear` | — | tela em branco |
| POST | `/api/kindle-ui` | `{"on": true\|false}` | liga/desliga a interface normal da Amazon |
| POST | `/api/reboot` | — | reinicia o Kindle |
| GET | `/api/leds` | — | LEDs que o sistema expõe (pode vir vazio, depende do modelo) |
| POST | `/api/led` | `{"name": "...", "brightness": N}` | acende/apaga um LED da lista |

### `/api/text` em JSON

```json
{
  "text": "CPU 42%\nRAM 7.1/16 GB",
  "font": "mono",       // bold (padrão) | regular | mono
  "size": 0,            // px; 0 = automático (maior que couber)
  "align": "left",      // center (padrão) | left | right
  "valign": "top",      // middle (padrão) | top
  "invert": false       // true = fundo preto
}
```

No tamanho automático, a fonte cresce até onde cabe, tentando manter cada linha inteira. Pra dados, use `"font": "mono"`
com `"align": "left"`.

### Exemplos

```bash
K=http://IP-DO-KINDLE:8080

curl -X POST --data-binary "Servidor OK" $K/api/text
curl -X POST -H "Content-Type: application/json" -d '{"text":"CPU 42%\nRAM 7 GB","font":"mono","align":"left","valign":"top"}' $K/api/text
curl -X POST --data-binary @grafico.png $K/api/image
curl -X POST -H "Content-Type: application/json" -d '{"rotation":90}' $K/api/rotation
curl -X POST -H "Content-Type: application/json" -d '{"light":0}' $K/api/light
curl $K/api/status
```

```python
import requests
K = "http://IP-DO-KINDLE:8080"
requests.post(f"{K}/api/text", json={"text": "fila: 3 vídeos\nGPU 61°C", "font": "mono", "align": "left"})
requests.post(f"{K}/api/image", data=open("grafico.png", "rb").read())
print(requests.get(f"{K}/api/status").json()["battery"])
```

```powershell
$K = "http://IP-DO-KINDLE:8080"
Invoke-RestMethod -Method Post -Uri "$K/api/text" -ContentType "application/json; charset=utf-8" `
  -Body ([Text.Encoding]::UTF8.GetBytes('{"text":"Olá do PowerShell"}'))
```

### Modo puxar (alternativa ao empurrar)

Com `source_url` configurado, o Kindle busca essa URL a cada `source_interval` segundos e redesenha quando o conteúdo
muda. Se a resposta for `image/*`, mostra a imagem. Se for qualquer outra coisa, mostra o corpo como texto.
O servidor de PC em `pc-server/` (`python pc-server/server.py`, porta 8090) serve de fonte: `{"source_url": "http://IP-DO-PC:8090/kindle.png"}`.

## Sobre a tela e-ink

- Cada desenho leva algumas centenas de ms e pisca um pouco. Atualizar 1 vez a cada 1–2 s é o limite prático.
  O painel junta pedidos em sequência e desenha só o último.
- Desenhos parciais deixam "fantasma". A cada `full_every` desenhos (padrão 10) ele faz um refresh completo.
  `/api/refresh` força um.
- Tela: 1072×1448, 300 dpi, tons de cinza. Imagens nesse tamanho (ou 1448×1072 com rotação 90/270) ficam
  mais nítidas.

## Ligando o Kindle no PC (USB)

1. `POST /api/kindle-ui {"on": true}` (ou o botão na página). A interface da Amazon volta.
2. Plugue o cabo. Ele entra no modo USB normalmente (`D:\`).
3. Depois de ejetar: `POST /api/kindle-ui {"on": false}` ou reinicie. O painel volta sozinho no boot.

Se o Kindle ligar já plugado no PC (em modo USB), o painel espera você ejetar antes de assumir a tela.
A API funciona nesse meio-tempo.

## Instalação

Pré-requisito: Kindle com jailbreak (testado com WinterBreak) **e o hotfix instalado** (é ele que roda o
`emergency.sh` no boot). Testado num Kindle Basic 11ª geração (2022), firmware 5.17.1.

1. Compile o servidor para ARM (veja Manutenção) e gere `painel/painel`.
2. Ligue o Kindle no PC e copie:
   - `kindle/emergency.sh` → raiz do Kindle (`D:\emergency.sh`)
   - `kindle/painel/boot.sh` e o binário `painel/painel` → `D:\painel\`
3. Ejete e reinicie o Kindle (segure o botão de ligar ~40 s). Em ~1 min a tela mostra "Painel pronto" e o IP.

Estrutura do repositório:

| Pasta | O que é |
|---|---|
| `painel/` | servidor em Go que roda no Kindle (API + página de controle) |
| `kindle/` | arquivos que vão para a raiz do armazenamento do Kindle |
| `pc-server/` | servidor opcional para PC (Python), fonte para o modo puxar |

## Como funciona por dentro

- O Kindle tem jailbreak (WinterBreak) e o hotfix. Em todo boot, o "bridge" do hotfix roda `/mnt/us/emergency.sh`
  como root (`D:\emergency.sh` pelo USB).
- `emergency.sh` copia `D:\painel\boot.sh` para `/tmp` e o executa. Esse supervisor:
  - **bloqueia a atualização automática da Amazon** (renomeia `otaupd`/`otav3`). Uma atualização apagaria o jailbreak.
  - copia `D:\painel\painel` (o servidor, binário Go para ARM) para `/tmp` e o roda, reiniciando se ele cair.
- O servidor desliga a interface da Amazon (o touch com defeito para de fazer qualquer coisa), mantém o Kindle
  acordado, libera a porta 8080 e o ping no firewall do Kindle, e religa o Wi-Fi se ficar 2 min sem IP.
- O estado (último texto/imagem, rotação, luz) fica em `/var/local/painel/` na memória interna e volta
  depois de reiniciar.
- Log ao vivo: `GET /api/log`. Arquivo no Kindle: `/tmp/painel.log`.

## Manutenção

- **Atualizar o servidor:** recompile, copie para `D:\painel\painel` e reinicie o Kindle.
  ```
  cd painel
  set GOOS=linux& set GOARCH=arm& set GOARM=7& set CGO_ENABLED=0& go build -trimpath -ldflags "-s -w" -o painel .
  ```
- **Testar no PC sem Kindle:** `go build -o painel-test.exe . && painel-test.exe`. Ele sobe na 8080 e só gera o PNG
  (`PAINEL_PORT` e `PAINEL_DATA` mudam porta e pasta de dados).
- **Desativar o painel:** crie o arquivo `D:\painel\DESLIGADO` e reinicie. Pra reativar, apague o arquivo.
- **Atualização da Amazon:** fica bloqueada. Pra liberar, use "Rename OTA binaries → Restore" no KUAL.
  Ao atualizar, o jailbreak e o painel podem se perder.
