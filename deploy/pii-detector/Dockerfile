# Reference detection service for the strict level of stored-content
# redaction. CPU only. The model is downloaded at build time, pinned
# to a revision, so the running container needs no network.
FROM python:3.12.14-slim-bookworm@sha256:392307d22300de8b5986851a12d9176dfc0fc073e65bf6523ebd7dcbeb23564e

# Pinned revisions: the GLiNER weights and the tokenizer and configuration
# of the encoder they were trained on, which the GLiNER configuration is
# pointed at so loading needs no network.
ARG MODEL_REVISION=1fcf13e85f4eef5394e1fcd406cf2ca9ea82351d
ARG ENCODER_REVISION=a0484667b22365f84929a935b5e50a51f71f159d

ENV PIP_NO_CACHE_DIR=1 PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 \
    HF_HOME=/models/hf HF_HUB_DISABLE_TELEMETRY=1 HF_HUB_DISABLE_XET=1
RUN pip install --index-url https://download.pytorch.org/whl/cpu torch==2.15.0 \
 && pip install gliner==0.2.30 sentencepiece==0.2.1 protobuf==7.36.2 && pip freeze > /requirements.lock
RUN python -c "from huggingface_hub import snapshot_download as d; \
d('urchade/gliner_multi_pii-v1', revision='${MODEL_REVISION}', local_dir='/models/gliner_multi_pii-v1'); \
d('microsoft/mdeberta-v3-base', revision='${ENCODER_REVISION}', local_dir='/models/mdeberta-v3-base', allow_patterns=['config.json', 'spm.model', 'tokenizer_config.json']); \
import json; p = '/models/gliner_multi_pii-v1/gliner_config.json'; c = json.load(open(p)); c['model_name'] = '/models/mdeberta-v3-base'; json.dump(c, open(p, 'w'))" \
 && HF_HUB_OFFLINE=1 TRANSFORMERS_OFFLINE=1 python -c "from gliner import GLiNER; m = GLiNER.from_pretrained('/models/gliner_multi_pii-v1', local_files_only=True); print(m.predict_entities('Maria Silva mora em Curitiba', ['person'], threshold=0.5))"

COPY app.py /app/app.py
RUN useradd --uid 10001 --no-create-home detector
USER 10001
ENV HF_HUB_OFFLINE=1 TRANSFORMERS_OFFLINE=1
EXPOSE 8080
HEALTHCHECK --interval=30s --timeout=5s --start-period=120s CMD python -c "import urllib.request; urllib.request.urlopen('http://127.0.0.1:8080/health')"
CMD ["python", "/app/app.py"]
