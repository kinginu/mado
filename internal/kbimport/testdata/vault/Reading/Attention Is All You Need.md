---
title: Attention Is All You Need
authors: [Vaswani, Shazeer, Parmar]
year: 2017
tags: [paper, ml]
---
The Transformer replaces recurrence with self-attention. Every position attends to every other position in one step, so the path length between any two tokens is constant.

## Scaled dot-product attention

$$\mathrm{Attention}(Q,K,V) = \mathrm{softmax}\!\left(\frac{QK^\top}{\sqrt{d_k}}\right)V$$

The scaling by $\sqrt{d_k}$ keeps the softmax out of its flat regions when $d_k$ is large.

> Attention is all you need, but positional encodings are all you forget.
> — a reviewer, probably

## Links

- Paper: [arXiv 1706.03762](https://arxiv.org/abs/1706.03762)
- The annotated version: https://nlp.seas.harvard.edu/annotated-transformer/
- DOI of the NeurIPS proceedings: https://doi.org/10.5555/3295222.3295349
- An old mirror without TLS: http://example.com/attention.html
