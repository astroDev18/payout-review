FROM python:3.13-slim
COPY --from=ghcr.io/astral-sh/uv:0.13.9 /uv /usr/local/bin/uv

WORKDIR /srv
COPY pyproject.toml uv.lock ./
# uv reads the lock offline; pip downloads, because uv's own resolver fails DNS on some
# Docker build hosts. The exported file pins every hash, so the install stays reproducible.
RUN uv export --frozen --no-dev --no-emit-project -o requirements.txt \
    && pip install --no-cache-dir --require-hashes -r requirements.txt
COPY synthetic ./synthetic

USER nobody
ENTRYPOINT ["python", "-m"]
CMD ["synthetic.service"]
