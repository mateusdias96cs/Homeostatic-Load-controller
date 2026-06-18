# Homeostatic Load Controller

Um projeto demonstrável em Go que reproduz uma **falha metaestável** (uma
tempestade de retentativas, ou retry storm) e mostra uma camada de controle de
carga inspirada na fisiologia humana prevenindo e se recuperando dessa falha.
Tudo isso comparado lado a lado com uma versão ingênua (naive) que não possui
nenhum controle.

O coração do projeto é uma comparação A/B limpa entre dois caminhos que
compartilham **todo** o restante do código e diferem **apenas** no controlador
de admissão:

- **Sem tratamento biológico, o `PassthroughController`.** Um proxy ingênuo de
  repasse (passthrough) que admite tudo: sem descarte de carga (load shedding) e
  sem disjuntor (circuit breaker). Este é o grupo de controle. Sob uma
  tempestade de retentativas, sua vazão útil (goodput) entra em colapso e
  permanece colapsada mesmo depois que o gatilho desaparece.
- **Com tratamento biológico, o `HomeostaticController`.** Três mecanismos
  trabalhando juntos que previnem o colapso e se recuperam dele:
  1. **Barorreceptor mais retroalimentação negativa** (regulação por
     set-point usando AIMD).
  2. **Descarte de carga por prioridade** (desvio circulatório, ou shunting).
  3. **Disjuntor com período refratário** (o freio vagal sobre a alça de
     retroalimentação positiva).

A única variável entre os dois caminhos é o controlador de admissão. Todo o
resto, o repasse, as métricas, o backend e o gerador de carga, é idêntico. É
exatamente isso que torna a comparação honesta.

> O escopo é estritamente controle de fluxo e resiliência de disponibilidade.
> Não há detecção de anomalias, detecção de intrusão nem análise de conteúdo de
> tráfego em nenhuma parte deste projeto.

## Diferenças principais entre as versões naive e homeostatic

Esta é a comparação central do projeto. As duas versões rodam o mesmo código de
repasse, o mesmo backend e o mesmo gerador de carga. Só muda o controlador.

| Aspecto | Versão naive (`PassthroughController`) | Versão homeostatic (`HomeostaticController`) |
|---------|----------------------------------------|----------------------------------------------|
| **Controle de admissão** | Nenhum. Admite todas as requisições. | Limite de admissão dinâmico via AIMD guiado por um set-point de latência. |
| **Descarte de carga** | Não descarta nada. | Descarta requisições de baixa prioridade primeiro e protege as de alta prioridade. |
| **Disjuntor** | Não existe. Sempre fechado. | Abre sob a tempestade, entra em meia abertura após o período refratário e fecha de novo quando se recupera. |
| **Comportamento durante o pico** | A vazão útil entra em colapso. | A vazão útil cai, mas de forma controlada. |
| **Comportamento no resfriamento** | A vazão útil continua no chão. O sistema não se recupera sozinho. Isso é metaestabilidade. | A vazão útil se recupera e volta a acompanhar a carga oferecida. |
| **Latência p99** | Sobe e permanece alta. | Tem um pico e depois volta para perto do set-point (cerca de 150ms). |
| **Reação à tempestade de retentativas** | A retroalimentação positiva se ignita e se mantém. | A alça de retroalimentação positiva é quebrada e o backlog de retentativas é drenado. |

Em resumo: a versão naive demonstra o problema (o sistema afunda e não volta
sozinho), e a versão homeostatic demonstra a solução (o sistema absorve o
choque, protege o que importa e se recupera por conta própria).

## Arquitetura

```
loadgen ──HTTP──▶ proxy ──HTTP──▶ backend
                    │                 │
              AdmissionController   semáforo (capacidade C) + fila limitada
              (naive | homeostatic)  + injeção de falha em tempo de execução
```

```
homeostatic-load-controller/
├── cmd/
│   ├── backend/      # o serviço com capacidade limitada (o tecido)
│   ├── proxy/        # proxy reverso com um controlador plugável
│   └── loadgen/      # o gerador de carga que cria a tempestade de retentativas
├── internal/
│   ├── admission/    # interface Controller + passthrough + homeostatic
│   ├── forward/      # núcleo de repasse compartilhado (idêntico para os dois modos)
│   └── metrics/      # coletores Prometheus compartilhados
└── deploy/           # docker-compose, prometheus, Grafana pré-provisionado
```

## Pré-requisitos

- Go 1.22 ou superior
- Docker e Docker Compose (para a pilha de observabilidade)
- `curl` (usado pela demonstração para injetar a queda de capacidade)

## Início rápido

```bash
# 1. Suba a pilha no modo do grupo de controle (naive).
make run-naive

# 2. Dispare a tempestade de retentativas. Isso também injeta uma queda de
#    capacidade no backend durante a fase de pico. Roda por cerca de 90s
#    (aquecimento → pico → resfriamento).
make attack

# 3. Abra o Grafana e observe o colapso.
#    http://localhost:3000  → painel "Homeostatic Load Controller"

# 4. Troque APENAS o controlador e repita.
make run-homeostatic
make attack

# 5. Derrube tudo.
make down
```

O comando `make demo` executa os passos 1 e 2 de ponta a ponta para o `MODE`
atual (o padrão é `naive`). Use `make demo MODE=homeostatic` para o outro
caminho.

Endpoints depois que a pilha está no ar:

| Serviço    | URL                          |
|------------|------------------------------|
| Grafana    | http://localhost:3000        |
| Prometheus | http://localhost:9090        |
| Proxy      | http://localhost:8080/work   |
| Backend    | http://localhost:8081/metrics|
| Loadgen    | http://localhost:8082/metrics|

## O protocolo experimental, passo a passo

1. **Aquecimento (cerca de 20s, em torno de 60% da capacidade).** O sistema
   está saudável. A vazão útil acompanha a carga oferecida, a latência é baixa e
   o limite de admissão (na versão homeostatic) fica alto.
2. **Pico (cerca de 30s, em torno de 150% da capacidade) mais a queda de
   capacidade.** O gerador de carga empurra acima da capacidade anunciada e, ao
   mesmo tempo, o `make attack` injeta uma janela de degradação (`degrade`) no
   backend (latência extra) para modelar uma perda transitória de capacidade. Os
   timeouts por requisição começam a disparar e o cliente retenta. A alça de
   retroalimentação positiva se ignita.
3. **Resfriamento (cerca de 40s, de volta a aproximadamente 60%).** A carga
   oferecida voltou a ser segura e a queda de capacidade acabou. **Este é o
   momento da verdade:**
   - **Naive:** a vazão útil permanece no chão. O tráfego de retentativas
     sozinho mantém o backend saturado e o sistema não se recupera sozinho. Isso
     é metaestabilidade.
   - **Homeostatic:** a vazão útil cai durante o pico e depois **se recupera**, à
     medida que o controlador descarta carga, protege a alta prioridade e dispara
     o disjuntor para drenar o backlog de retentativas.

Ajuste tudo via flags ou variáveis de ambiente (veja `--help` em cada binário,
ou os blocos `command:` no arquivo `deploy/docker-compose.yml`).

## O que observar em cada painel

| Painel | Naive | Homeostatic |
|--------|-------|-------------|
| **Carga oferecida vs vazão útil** | a vazão útil entra em colapso e fica no chão durante todo o resfriamento | a vazão útil cai e depois se recupera em direção à carga oferecida |
| **Latência p99 ponta a ponta** | sobe e permanece alta | tem um pico e depois volta para perto do set-point (cerca de 150ms) |
| **Limite de admissão** | `+Inf` (sem limite) | cai rápido (multiplicativamente) sob estresse e sobe devagar (aditivamente) |
| **Descarte por prioridade** | nada é descartado | a baixa prioridade é descartada primeiro e a alta prioridade é protegida |
| **Estado do disjuntor** | sempre fechado | abre sob a tempestade, entra em meia abertura após o período refratário e fecha de novo |
| **Taxa de retentativas** | permanece alta durante o resfriamento | drena de volta até zero |

## Como os três mecanismos se mapeiam na fisiologia

Os três vivem apenas em `internal/admission/homeostatic.go` e
`internal/admission/breaker.go`:

1. **Barorreceptor mais retroalimentação negativa.** Uma EWMA (média móvel
   exponencialmente ponderada) da latência p99 observada conduz um limite de
   admissão AIMD em direção a um set-point de latência. Abaixo do set-point, o
   limite aumenta de forma aditiva e lenta. Acima dele, o limite cai de forma
   multiplicativa e rápida. É o análogo da vasoconstrição reflexa.
2. **Descarte de carga por prioridade.** As requisições carregam o cabeçalho
   `X-Priority: high|low`. Quando o sistema passa do limite, a baixa prioridade é
   rejeitada primeiro (um 503 rápido), enquanto a alta prioridade mantém uma
   margem de folga. É como o corpo desviando sangue da pele e do intestino para
   proteger o cérebro e o coração.
3. **Disjuntor com período refratário.** Uma janela deslizante acompanha a taxa
   de erros e timeouts do backend. Ao cruzar um limiar, o disjuntor abre (falha
   rápido, protege o backend e quebra a alça de retentativas). Depois de um
   período refratário, ele entra em meia abertura e admite algumas requisições de
   sondagem. Um sucesso o fecha e uma falha o reabre.

## Gravando um GIF do painel

Depois de uma execução, capture o painel do Grafana para que o contraste fique
visível no repositório:

1. Defina o intervalo de tempo do painel para cobrir uma execução completa (por
   exemplo, `Last 5 minutes`).
2. Grave a janela do navegador durante o `make attack` com qualquer gravador de
   tela. Por exemplo, no Linux:
   ```bash
   # grava a tela em demo.mp4; pressione q no terminal para parar
   ffmpeg -y -f x11grab -framerate 15 -i :0.0 demo.mp4
   # converte para um GIF para o README/RESULTS
   ffmpeg -i demo.mp4 -vf "fps=10,scale=1200:-1:flags=lanczos" demo.gif
   ```
3. Salve o GIF e as capturas de tela de cada painel e depois preencha o
   `RESULTS.md`.

## Referência de configuração (valores padrão)

| Componente | Principais ajustes (flag / env) | Padrão |
|------------|---------------------------------|--------|
| backend | `-concurrency` / `BACKEND_CONCURRENCY` | 20 |
| backend | `-queue-max` / `BACKEND_QUEUE_MAX` | 200 |
| backend | `-base-latency-ms` / `BACKEND_BASE_LATENCY_MS` | 100 |
| proxy | `-mode` / `MODE` | naive |
| proxy | `-latency-set-point-ms` / `HOMEO_SET_POINT_MS` | 150 |
| proxy | `-sla-ms` / `PROXY_SLA_MS` | 200 |
| loadgen | `-warmup-rate` / `LOADGEN_WARMUP_RATE` | 120 (cerca de 60% de C) |
| loadgen | `-spike-rate` / `LOADGEN_SPIKE_RATE` | 300 (cerca de 150% de C) |
| loadgen | `-cooldown-rate` / `LOADGEN_COOLDOWN_RATE` | 120 (cerca de 60% de C) |
| loadgen | `-timeout-ms` / `LOADGEN_TIMEOUT_MS` | 200 |
| loadgen | `-max-retries` / `LOADGEN_MAX_RETRIES` | 3 |
| loadgen | `-high-ratio` / `LOADGEN_HIGH_RATIO` | 0.25 |

A capacidade efetiva do backend é aproximadamente `concurrency / base-latency`
(cerca de 20 / 0.1s, ou seja, **200 req/s**), então o pico de 300 req/s
representa cerca de 150% da capacidade.

## Rodando sem Docker

Cada binário roda de forma independente:

```bash
go run ./cmd/backend &
MODE=homeostatic go run ./cmd/proxy &
go run ./cmd/loadgen -csv run.csv &
# injete a queda durante o pico:
sleep 20 && curl -X POST 'http://localhost:8081/admin/degrade?extra_latency_ms=150&duration_s=30'
```
