# LongMemEval retrieval

Measures whether ChronoDB finds the right memories in long chat histories, using the 500 questions of [LongMemEval-S](https://github.com/xiaowu0162/LongMemEval) (cleaned release).

Every chat turn is stored as one fact: its embedding, valid from the time of its session, with a tag for the question whose history it belongs to. All histories share one database. Each search asks for the turns nearest to a question, and their sessions are graded against the ones LongMemEval marks as evidence. The same is done with an exact scan, which shows how much the index itself loses.

**These are retrieval scores.** They are not comparable with published LongMemEval accuracy, for which a language model answers the questions and another grades the answers.

Following LongMemEval, the 30 questions that have no answer in the history are left out.

## Run it

You need Python 3 and two downloads:

- `longmemeval_s_cleaned.json` from [xiaowu0162/longmemeval-cleaned](https://huggingface.co/datasets/xiaowu0162/longmemeval-cleaned)
- `onnx/model.onnx` and `tokenizer.json` from [BAAI/bge-small-en-v1.5](https://huggingface.co/BAAI/bge-small-en-v1.5), in one directory

```bash
python3 -m venv tmp/lme && tmp/lme/bin/pip install grpcio protobuf numpy 'onnxruntime==1.32.0' 'tokenizers<0.23'

go run ./cmd/chronod --db ./tmp/lme-db    # an empty database, in another terminal

tmp/lme/bin/python bench/longmemeval/run.py \
  --data longmemeval_s_cleaned.json --model ./bge-small-en-v1.5 \
  --cache tmp/lme-vectors.npz --out tmp/lme.json
```

Embedding about 190,000 distinct turns takes most of the time. They are kept in the `--cache` file for later runs. Turns longer than 512 tokens, the model's limit, are cut.

To measure exact vectors, start the server with `--vector-type float32` and another empty database.

## Two ways to ask

- **All sessions** searches a question's whole history, as LongMemEval does.
- **Before the question** adds `valid_at`, so sessions dated after the question are left out. For 41 questions the data marks evidence that is dated after the question itself, so this setting cannot find it and scores lower. That is a property of the data.

## Results

Measured on 2026-12-16 on an AWS c7i.4xlarge with the default SQ8 server and `bge-small-en-v1.5` embeddings: 470 questions over 246,738 turns, 30,857 of them cut at 512 tokens.

| Search | any@5 | all@5 | all@10 | NDCG@10 |
| --- | ---: | ---: | ---: | ---: |
| All sessions, exact scan | 0.985 | 0.917 | 0.966 | 0.930 |
| All sessions, ChronoDB | 0.985 | 0.915 | 0.964 | 0.930 |
| Before the question, exact scan | 0.947 | 0.832 | 0.879 | 0.876 |
| Before the question, ChronoDB | 0.947 | 0.830 | 0.879 | 0.877 |

`any` means that at least one evidence session was among the first 5 or 10, `all` that every one was. The median search for 10 turns took 0.95 ms, the 99th percentile 1.52 ms. No result came from another question's history.
