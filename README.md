> [!CAUTION]
> This code is entirely written by an LLM.  I use it myself and it does
> what I expect, but I can't guarantee anything.\
> I find it useful and it does something I couldn't find elsewhere.

<p align="center"><img src="web/static/fotomi.svg" alt="" width="160"></p>

# Fotomi

A self-hosted photo and video library that implements a subset of the
[Immich](https://immich.app) API, so the Immich mobile apps can back up to it.
It also includes a basic web interface to expose these features.

Login is via OIDC only.

The main motivation for this is that Immich itself and its ML container are
fairly unhappy on Alpine-based containers and this is a deal breaker for me.
I think if you're happy running normal containers, you should be looking at
running Immich itself, but if you want a self-contained, lightweight alternative
that happens to work nicely on Alpine - look no further, or don't, I'm not the
boss of you.

## Documentation

- [Configuration](docs/config.md)
- [Implemented Immich API](docs/immich-api.md)
- [Development](docs/dev.md)
