#!/usr/bin/env bash
# Downloads the pinned DistilBERT INT8 test model into the directory given as
# the first argument and verifies every file against its SHA-256.
set -euo pipefail

dest="${1:?usage: fetch-model.sh <dir>}"
repo=Xenova/distilbert-base-multilingual-cased-ner-hrl
revision=c2a4dbf593c57f47004c5bc2d3770d311aee9c43

mkdir -p "$dest/onnx"
cd "$dest"
while read -r sum file; do
  if [ ! -f "$file" ]; then
    curl -fsSL --retry 3 -o "$file" "https://huggingface.co/${repo}/resolve/${revision}/${file}"
  fi
  echo "${sum}  ${file}" | sha256sum -c -
done <<'SUMS'
38847be4dc6699b1218a749ed69f888c2ccc7b4deba98e3c4a1cac8cb34d54c8 config.json
bf1b59b7b11c95f194f51708d918eea378e09d05f84c0e1656dc5180e8117088 tokenizer.json
2d61ce6c7646881e0e7ef08e3b5dd655a19553ab85c41b1a3c27090a63ff6f49 tokenizer_config.json
b6d346be366a7d1d48332dbc9fdf3bf8960b5d879522b7799ddba59e76237ee3 special_tokens_map.json
24a0b98f4dd4cd92842f5a541272f86f760225a64a29928eddef14bdb2edb986 onnx/model_quantized.onnx
SUMS
