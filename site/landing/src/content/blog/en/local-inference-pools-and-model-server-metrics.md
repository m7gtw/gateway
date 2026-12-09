---
title: "Local inference pools and model server metrics"
description: "Model servers you host become pools of health-checked replicas behind one alias, and the gateway can scrape their own Prometheus metrics into /metrics."
date: 2026-12-04
author: team
category: article
tags: [providers, observability, feature-flags]
docs:
  - title: Local inference
    href: /docs/features/local-inference/
  - title: llama.cpp
    href: /docs/features/local-inference-llama-cpp/
  - title: MLX
    href: /docs/features/local-inference-mlx/
  - title: Ollama
    href: /docs/features/local-inference-ollama/
  - title: vLLM
    href: /docs/features/local-inference-vllm/
  - title: Model server metrics
    href: /docs/features/observability/#model-server-metrics
draft: false
---

With `local_inference` on, model servers you host sit behind the gateway as pools of replicas: llama.cpp with Metal, MLX and Ollama on a Mac, vLLM on NVIDIA through Docker or Kubernetes, or any of them on the CPU. The gateway health-checks every replica, sends traffic only to the ready ones and spreads requests by how busy each one is.

## The smallest pool

A pool can register servers that already run and give them one alias:

```yaml
features:
  local_inference: true
local_inference:
  pools:
    - id: qwen
      backend: vllm
      model: qwen05
      alias: local-qwen
      endpoints:
        - url: http://10.0.0.5:8000/v1
        - url: http://10.0.0.6:8000/v1
```

Each replica becomes a provider connection named `qwen-r1`, `qwen-r2`, so the router, the circuit breaker, the request log and the metrics treat it like any other destination. The alias routes with `least_busy`: each request goes to the ready replica with the fewest requests in flight. That ordering needs the `routing_strategies` flag, which is on in the shipped configuration. A key calls `local-qwen` like any model; with no replica ready the call answers `503 replica_not_ready`.

Pools are set in the YAML, through `/api/v1/admin/local-inference` and on the console's **Local inference** screen.

## Letting the gateway start the servers

In `supervise` mode the gateway process starts each replica, restarts it with a doubling backoff when it dies or stops answering, and leaves it **Failed** after `restart.max_per_hour` restarts in one hour (6 by default). Each state comes with its reason, the last exit and the last line the process wrote. A stop drains first.

What a gateway may execute is decided in the YAML at start and cannot be set through the API or the console: `local_inference.supervise`, the executables under `local_inference.runtimes`, the weight directories in `model_dirs` and the images in `container_images`. The gateway never downloads weights and never installs a model server.

Supervision belongs to one gateway process on the host that has the GPU. With several gateway replicas, use `register`.

## GPUs, one flag each

Each GPU capability has its own flag, all off by default: `local_inference_gpu`, `local_inference_metal`, `local_inference_nvidia` and `local_inference_mig` (one replica per MIG slice). With all of them off, pools serve on the CPU. The rule is one replica per GPU or MIG slice.

## The servers' own metrics

A model server knows what the gateway cannot see from outside: its queue, its cache, its own first token. With `provider_metrics_scrape` on, the gateway scrapes the Prometheus metrics of every connection that sets `metrics_path` and shows them in `/metrics` and the OTLP metrics export, with the connection ID as the `provider` label:

```text
vllm:num_requests_running{provider="vr1",model_name="qwen05"} 3
gateway_provider_metrics_up{provider="vr1"} 1
```

llama.cpp and vLLM pool replicas declare `/metrics` themselves. The path is read only on the host of `base_url`, redirects are refused and no credential goes with the scrape unless you set `metrics_credential`. By default it runs every 15 seconds, keeps 500 series per connection and only the `vllm:` and `llamacpp:` families.

All six flags are off by default and are Community flags. The GPU flags build on each other: `local_inference_metal` and `local_inference_nvidia` need `local_inference_gpu`, and `local_inference_mig` needs `local_inference_nvidia`. [Local inference](https://m7gtw.com/docs/features/local-inference/) has a page per backend.

Available in [m7gtw 0.0.1](https://github.com/m7gtw/gateway/releases/tag/v0.0.1).
