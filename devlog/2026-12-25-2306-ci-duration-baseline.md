# CI Duration Baseline Before the PR CI Work

This freezes the first-attempt CI numbers that the #5059 units and the final
proof (#5058) compare against. It covers every `pull-request.yml` run and
every `main` push of `daemon-ci.yml`, `app-ci.yml`, and `scripts-ci.yml`
created from `2026-12-20T00:00:00Z` through `2026-12-26T04:00:00Z`: 115 pull
request runs and 70 pushes, before any #5059 change to CI merged.
`daemon/README.md` (CI Shards And Coverage Evidence) defines the classes and
measures, and how to rebuild the cohort.

## Medians

Seconds, over clean runs: complete and successful on the first attempt.

| Class | Runs | Clean | Lost | Wall | Path execution | Path queue wait | Longest job |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `fleet-mini:daemon` | 25 | 24 | 0 | 252 | 192 | 41 | 178 |
| `fleet-mini:app+daemon` | 9 | 9 | 0 | 262 | 143 | 121 | 203 |
| `fleet-mini:app` | 5 | 5 | 0 | 272 | 169 | 38 | 215 |
| `fleet-mini:scripts` | 8 | 8 | 0 | 256.5 | 211.5 | 29.5 | 205 |
| `xcode-27:daemon` | 34 | 12 | 18 | 1170.5 | 480 | 643 | 469.5 |
| `xcode-27:app+daemon` | 9 | 2 | 6 | 1229.5 | 442.5 | 785.5 | 530.5 |
| `xcode-27:app` | 5 | 0 | 5 | none | none | none | none |
| `xcode-27:scripts` | 10 | 5 | 4 | 568 | 266 | 320 | 256 |
| `scripts-only` | 4 | 4 | 0 | 276 | 246 | 26.5 | 236.5 |
| `docs-or-tiny` | 6 | 6 | 0 | 51 | 33.5 | 14.5 | 30 |
| `main:daemon-ci` | 34 | 13 | n/a | 1802 | 665 | 937 | 652 |
| `main:app-ci` | 13 | 13 | n/a | 254 | 229 | 6 | 229 |
| `main:scripts-ci` | 23 | 23 | n/a | 220 | 213 | 6 | 213 |

**Too thin to support a median:** `xcode-27:app` has no clean run and
`xcode-27:app+daemon` has two, so its row is only an indication. A hosted
runner never arrived for 11 of the other 12. Later attempts don't fill the gap,
because a rerun hides the loss that caused it. `fleet-mini:app` (5 runs),
`xcode-27:scripts` (5), and `scripts-only` (4) are small samples too.

**The #5059 targets came from a smaller sample.** That tracker measured 40
clean runs, so its starting points differ from these:

| Target | #5059 | This baseline |
| --- | ---: | ---: |
| `fleet-mini:daemon` wall | 245 | 252 |
| `fleet-mini:app+daemon` wall | 280 | 262 |
| `fleet-mini:app` wall | 310 | 272 |
| `xcode-27:daemon` longest job | 559 | 469.5 |
| `xcode-27:app+daemon` longest job | 530 | 530.5 (2 runs) |
| `scripts-only` wall | 276 | 276 |

This note moves no target; that is the owner's call.

## Fleet-mini Budget

Runner seconds over every run, failed and cancelled ones included. Compare
windows by seconds per run, because they hold different amounts of work.

| Class | Runs | Seconds | Seconds per run |
| --- | ---: | ---: | ---: |
| `fleet-mini:daemon` | 25 | 4,318 | 172.7 |
| `fleet-mini:app+daemon` | 9 | 3,705 | 411.7 |
| `fleet-mini:app` | 5 | 1,705 | 341.0 |
| `fleet-mini:scripts` | 8 | 830 | 103.8 |
| `main:daemon-ci` | 34 | 9,445 | 277.8 |
| `main:app-ci` | 13 | 659 | 50.7 |
| All pull requests | 115 | 10,558 | 91.8 |
| All pushes to `main` | 70 | 10,104 | 144.3 |
| **Total** | 185 | 20,662 | 111.7 |

`swift-build-cache.yml` runs on `xcode-27`, so its warmups add nothing here.

## Daemon-Only Convergence Phases

Seconds, from `scripts/convergence-phases.py --daemon-only --pool <pool>`
over the same window. Loading and build count only the jobs that ran
`swift build`; the rest restored an exact build.

| Phase | `fleet-mini` median | Range | Jobs | `xcode-27` median | Range | Jobs |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| total | 137.0 | 93.0 to 376.0 | 24 | 469.5 | 233.0 to 687.0 | 12 |
| setup | 30.0 | 5.0 to 79.0 | 24 | 65.0 | 44.0 to 121.0 | 12 |
| daemon build | 11.0 | 4.0 to 137.0 | 24 | 85.0 | 26.0 to 99.0 | 12 |
| harness | 1.2 | 0.9 to 7.7 | 24 | 5.1 | 3.1 to 7.3 | 12 |
| loading | 4.3 | 1.8 to 6.0 | 9 | 21.9 | 3.6 to 27.0 | 11 |
| build | 53.0 | 9.3 to 74.7 | 9 | 74.3 | 19.3 to 269.5 | 11 |
| tests | 7.0 | 5.0 to 20.7 | 24 | 22.3 | 13.6 to 31.6 | 12 |
| ephemeral | 11.0 | 8.0 to 31.0 | 24 | 28.5 | 18.0 to 39.0 | 12 |
| darwin | 55.0 | 40.0 to 94.0 | 24 | 144.5 | 78.0 to 176.0 | 12 |

One more `xcode-27` job qualified on its first attempt, in failed run
50572921499. That run was rerun, and the script reads only the latest
attempt, so the job isn't counted. It would not have been a clean run.

## Actions Caches

Taken at `2026-12-26T04:53Z`.

| Key prefix | Entries | Bytes |
| --- | ---: | ---: |
| `daemon-build-v2` | 12 | 2,536,915,799 |
| `swift-build-v3` | 4 | 821,190,002 |
| `swiftpm-Linux` | 3 | 569,175,407 |
| `app-generate-v1` | 1 | 306,447,239 |
| `swift-linux-build-v1` | 2 | 299,204,400 |
| `swiftpm-mirror-v1` | 1 | 220,054,559 |
| `go-mod` | 2 | 183,022,344 |
| `convergence-harness-v2` | 3 | 129,675,865 |
| `swift-comment-tools-build-v1` | 1 | 90,356,536 |
| `convergence-harness-v1` | 2 | 29,271,295 |
| `daemon-lint-v1` | 3 | 7,417,427 |
| **Total** | 34 | 5,192,730,873 |

## Measurement Choices

- **Chose classes over a fixed job list.** The old cohort check named every
  daemon job, so it rejected every current run. The #5059 units change that
  list again before the proof, and a check that must be edited in between
  can't compare the two sides.
- **Counted `macos-main queue wait` as queue, not execution.** The job only
  waits for pull requests to leave the pool. Counted as work, it would have
  been the longest job of a typical `main` daemon run (913 s, not 652 s) and
  hidden the tests.
- **Counted only failed runs as acquisition losses.** A push or pull request
  run cancelled as a whole was superseded. All 20 cancelled `daemon-ci.yml`
  pushes are that kind.
- **Judged a job finished by its conclusion, not its status.** GitHub left one
  successful job in run 51448405481 at `in_progress` for good. Going by
  status would have dropped a clean run.

Revisit when a class is renamed or split, or when a pool is added: the
comparison then needs a mapping from the old classes to the new ones.

## Runs

`clean` entered the medians; `lost` marks an acquisition loss.

| Run | Attempt | Head | Class | Outcome |
| --- | --- | --- | --- | --- |
| 51892853101 | 1 | `be0c9bce0710f1e349c3b1d9d30e012291d2b9f5` | `fleet-mini:daemon` | clean |
| 51662715083 | 1 | `de4fc63f7c6797471aff7aef3957b8fe67dc8d98` | `fleet-mini:daemon` | clean |
| 51619587701 | 1 | `5f438d04c6f91ec4976c1ac1a954686ab295e6e6` | `fleet-mini:daemon` | clean |
| 51536315334 | 1 | `19a7018c3cfbc0ebd9ed2a147295764be0c8c883` | `fleet-mini:daemon` | clean |
| 51534473614 | 1 | `4cb2c0ab2b7a9d4136972981b5c446f5815eba42` | `fleet-mini:daemon` | clean |
| 51533650242 | 1 | `960e112f1c4d11e78a54bdcca78d6be23be6db35` | `fleet-mini:daemon` | clean |
| 51531573701 | 1 | `0234393327a0cebe16fe807a04f0eb6859fe4d22` | `fleet-mini:daemon` | failure |
| 51522565404 | 1 | `5095246de98b90fd455b35817ed1d60fbfb13841` | `fleet-mini:daemon` | clean |
| 51521367095 | 1 | `e9071f6536a081a4f96404efc1aaf50921602575` | `fleet-mini:daemon` | clean |
| 51520748129 | 1 | `c3c0d602ce952593437c50cf2ea8be9b1ed17143` | `fleet-mini:daemon` | clean |
| 51517741918 | 1 | `4a056004e6379268baee2450805e6eaa9db38c62` | `fleet-mini:daemon` | clean |
| 51516846125 | 1 | `f6c33b927159bc5575dbc3a7e07fd23a139b6be8` | `fleet-mini:daemon` | clean |
| 51516138031 | 1 | `0847836b276008ccdb922f826049bce05fc7812b` | `fleet-mini:daemon` | clean |
| 51515336398 | 1 | `41ca70b62ad2e22e827d328b5f8d08f05325704e` | `fleet-mini:daemon` | clean |
| 51514706039 | 1 | `b94bf5501f908e519d2ec86bbb67a27f11ecc7a5` | `fleet-mini:daemon` | clean |
| 51513857947 | 1 | `70d6f5e4752c1b76fe449e1991246a24d483f89d` | `fleet-mini:daemon` | clean |
| 51513240935 | 1 | `359c27998a56797eb40fce62456eb64480c1ec58` | `fleet-mini:daemon` | clean |
| 51456871760 | 1 | `a21ea9b9fec4de52100c07ace7bc9f527663dc95` | `fleet-mini:daemon` | clean |
| 51456173535 | 1 | `c57f7c7925c86b5db619fd209f8e81056b1ab3a8` | `fleet-mini:daemon` | clean |
| 51442630811 | 1 | `580017800b758b8e9ce2efc2dd0f0ca56fdda7d1` | `fleet-mini:daemon` | clean |
| 51441890616 | 1 | `73894357cc907059e253c027a8fb7a7267de0a97` | `fleet-mini:daemon` | clean |
| 51395402657 | 1 | `3ac701583cdb4bfeae361a07937f31fe9d9631f1` | `fleet-mini:daemon` | clean |
| 51365276438 | 1 | `1cc67e9f2456894851b0640c5bf06c73cfe7a3fb` | `fleet-mini:daemon` | clean |
| 51361318566 | 1 | `d0e73ba420d87a655452f6ba5a939c5f32472242` | `fleet-mini:daemon` | clean |
| 50561534200 | 1 | `2b8442885450614963f21f9c2c3c227239e294b9` | `fleet-mini:daemon` | clean |
| 51643988163 | 1 | `6ca1a163dc0827cf542f18a6c3f79e05e1a62c28` | `fleet-mini:app+daemon` | clean |
| 51623157118 | 1 | `5b07fdd41cc4bb67ded9afd18f753e5588d047da` | `fleet-mini:app+daemon` | clean |
| 51618731332 | 1 | `b3dbbec68b85245c10d47fa24dd56dce538123ee` | `fleet-mini:app+daemon` | clean |
| 51526722944 | 1 | `beae0a8a2155c62c47c0aa6ecd7b7e09af3e6816` | `fleet-mini:app+daemon` | clean |
| 51524630108 | 1 | `044b308a71dba28ce4a06421aa5a1c1a6546eb2d` | `fleet-mini:app+daemon` | clean |
| 51523675242 | 1 | `2139ad3b7367672a8d57e130e3702bbd368a86f7` | `fleet-mini:app+daemon` | clean |
| 51519045052 | 1 | `f857f1d8c013d64c5e94749760fd038777de5198` | `fleet-mini:app+daemon` | clean |
| 51412733392 | 1 | `3b81c891f608bc8db3cd7d5b7cccf226ae93bee4` | `fleet-mini:app+daemon` | clean |
| 50561102050 | 1 | `6161e14ca95c71e1b71ce603ebe71f35b2915cd1` | `fleet-mini:app+daemon` | clean |
| 51620536601 | 1 | `12d10b2f120a6e38caebdb53dcd78d27dd83d386` | `fleet-mini:app` | clean |
| 51535240147 | 1 | `11534fd02a0cb1329ae2fbb004c2037611ff8f7c` | `fleet-mini:app` | clean |
| 51455216092 | 1 | `529a0a040455843acc827e9b73f0b54c0e653410` | `fleet-mini:app` | clean |
| 51452145074 | 1 | `cd58b18bed2a9c0e2de4197c815e927a89b50042` | `fleet-mini:app` | clean |
| 51387966992 | 1 | `28fda3766a16eb14f3b15a8a3625d2312a08d913` | `fleet-mini:app` | clean |
| 51519834491 | 1 | `747d16b04433fd07ec3747b3e93997fad386d9e3` | `fleet-mini:scripts` | clean |
| 51512471450 | 1 | `cf3ed9c7db3209ff94d2a62e030b4456429e0faf` | `fleet-mini:scripts` | clean |
| 51452670981 | 1 | `8d83fdb1c387feef6564c37af9da128608de579a` | `fleet-mini:scripts` | clean |
| 51443850556 | 1 | `3fc56bba0d44ab5fe5cf895d39488ad508848fe0` | `fleet-mini:scripts` | clean |
| 51404461801 | 1 | `daaeb946ee1b34ccacbf393e9b07cfd1537af210` | `fleet-mini:scripts` | clean |
| 51366527503 | 1 | `0e39bf6d1ac1deb3d2e1a4517a85c3cb0771386f` | `fleet-mini:scripts` | clean |
| 51363442277 | 1 | `d7b22dbba7a16a9b8acaaefe56c9af9dd3f951f0` | `fleet-mini:scripts` | clean |
| 51362433466 | 1 | `d756a2f207abab179e1387bb27145abd3f79f858` | `fleet-mini:scripts` | clean |
| 51674987470 | 1 | `ca2d0d276309452b783b4d5b07ea6ed96a577c51` | `xcode-27:daemon` | failure, lost |
| 51664712767 | 1 | `de5ca4fee0470b6dd8e2813172338fbb8ac397ae` | `xcode-27:daemon` | clean |
| 51662801025 | 1 | `a81a4d562725849d5869da1b2a18ddf42601ac13` | `xcode-27:daemon` | clean |
| 51641364842 | 1 | `69c9fdbd64aa88d6f37d8ee691f79b187ed58e1b` | `xcode-27:daemon` | failure, lost |
| 51636527912 | 1 | `4f32b982cf621ef645760e7ca7ce81c9bc812e0c` | `xcode-27:daemon` | failure, lost |
| 51536349321 | 1 | `23f3987cf44f2216640caaf51ce245659290f55f` | `xcode-27:daemon` | clean |
| 51527810914 | 1 | `03ac2e6ead58899a51f7f461bca0e8e1a8a7c35d` | `xcode-27:daemon` | clean |
| 51526090082 | 1 | `9b74853af66be4fb56d1522a3f4bd409ea4004da` | `xcode-27:daemon` | clean |
| 51524819419 | 1 | `1bc0d16d4feadbcf0e665a5d13095dfa9495465b` | `xcode-27:daemon` | failure, lost |
| 51470819958 | 1 | `bca86116089efc8247527ff932bc7bec8d726236` | `xcode-27:daemon` | clean |
| 51469805252 | 1 | `37c69a1523894cb3db59027f55a0cd248384db05` | `xcode-27:daemon` | failure, lost |
| 51469049446 | 1 | `6e215346a6a39e38005223351c242d8c8e7a1952` | `xcode-27:daemon` | cancelled |
| 51467917241 | 1 | `bfacef1d037776c254e901ec71306f3a29e1ae3d` | `xcode-27:daemon` | cancelled |
| 51463801698 | 1 | `abc369e8d2bc2a8d6e81fbed36b913cc2acdfee3` | `xcode-27:daemon` | clean |
| 51463321293 | 1 | `42a90765723f7dddaa249b01a0066aeb7f0964b2` | `xcode-27:daemon` | clean |
| 51461750505 | 1 | `6ee84914d060b007623037996bfe003c4d3302c4` | `xcode-27:daemon` | failure, lost |
| 51457635330 | 1 | `1cff3729d237212da62063d1431051bdf4f6d0f2` | `xcode-27:daemon` | clean |
| 51456475843 | 1 | `03f779c36d59d118a9a77619f2680b37907615ab` | `xcode-27:daemon` | failure, lost |
| 51455454436 | 1 | `38ccfb5a76e9aa453191c6e9c1f71400f2511417` | `xcode-27:daemon` | failure, lost |
| 51451072467 | 1 | `457129dc3d07a129174420ac24b0b1ce85da9dcb` | `xcode-27:daemon` | failure, lost |
| 51448405481 | 1 | `07bd04f3c2b1edf0b3cfe0b346ecae08b361d40d` | `xcode-27:daemon` | clean |
| 51448068126 | 1 | `a12bc3c533744b9f039688ebf6c582986718d36b` | `xcode-27:daemon` | failure, lost |
| 51444983742 | 1 | `76dce1cef55b2cc2fa51c7091073a62d472a8e52` | `xcode-27:daemon` | failure, lost |
| 51443880658 | 1 | `bffa53df5db41f3dbe7362da2d852b6bbbb47b0d` | `xcode-27:daemon` | failure, lost |
| 51441985200 | 1 | `ec29ff99e26f55bf548f39b5ce61b59c0e55244e` | `xcode-27:daemon` | cancelled |
| 51440743147 | 1 | `15e526f18cce270ae76645e8145f535124d3942a` | `xcode-27:daemon` | failure, lost |
| 51435360723 | 1 | `f9796a1498af87e484e3736adaaf8f67c9a8e53e` | `xcode-27:daemon` | clean |
| 51435219092 | 1 | `bda314dca26eb74725f142f29f16a00102f8bd72` | `xcode-27:daemon` | failure, lost |
| 51432417674 | 1 | `6b3a6d0bd820b3a495c0e40eb700df6240c65006` | `xcode-27:daemon` | failure, lost |
| 51366279089 | 1 | `1d3fc04539653005164ad36dfc8a4f4a551910c4` | `xcode-27:daemon` | failure, lost |
| 51182139389 | 1 | `403256afa4567933c7c54f072455d87359e88c3f` | `xcode-27:daemon` | failure, lost |
| 51176698883 | 1 | `7192c0af39fb36e4d0409da5cd2234ddd536b57b` | `xcode-27:daemon` | clean |
| 51160252823 | 1 | `e5115199f0e10bf8157ba14b9cb839e18156337a` | `xcode-27:daemon` | failure, lost |
| 50572921499 | 1 | `84b227d55c26e8f3fa37894d9af135e1bbfda17c` | `xcode-27:daemon` | failure |
| 51632760495 | 1 | `6913ca6ad2ccc23a0c6d0cb003b5078ec9948dfb` | `xcode-27:app+daemon` | failure, lost |
| 51545019890 | 1 | `539418af1aea9b97d40810c1ae6fdf25a1111565` | `xcode-27:app+daemon` | failure, lost |
| 51536622573 | 1 | `68c58307cd1031f618886db6edddd650dd4f8d4a` | `xcode-27:app+daemon` | clean |
| 51518369728 | 1 | `45a7a8b47246116cefd7efce508b777b78e08d32` | `xcode-27:app+daemon` | clean |
| 51517692235 | 1 | `a2406df1f7755390af79e9394996b3726ba2fe85` | `xcode-27:app+daemon` | failure, lost |
| 51516326924 | 1 | `84e3e5c02b3864ad42e2315d979aa1a92f505680` | `xcode-27:app+daemon` | failure, lost |
| 51451747096 | 1 | `e8d53a7068a018d085d7ee67adcbe1fc90af0345` | `xcode-27:app+daemon` | failure, lost |
| 51451254921 | 1 | `6a90008ea8c4db6d1644386aca050b813d84a033` | `xcode-27:app+daemon` | cancelled |
| 51388460355 | 1 | `418d1822bd170a4807dff9bdd8c93c9fd3b75cd9` | `xcode-27:app+daemon` | failure, lost |
| 51541882710 | 1 | `dfa87a33823991b34210a91d1cedf27a46d18cb0` | `xcode-27:app` | failure, lost |
| 51526780436 | 1 | `9cfa5061f82e4fad5163a6d349609bc254e643b8` | `xcode-27:app` | failure, lost |
| 51435669987 | 1 | `afd6eae87a19810ec3b46277ffe436e20fe2df0c` | `xcode-27:app` | failure, lost |
| 51435302791 | 1 | `a8518e6cd531705a980f5896fcf1d6e1dd9f6398` | `xcode-27:app` | failure, lost |
| 51366682585 | 1 | `3507ca000249938395a844da8d76992f2a318ea9` | `xcode-27:app` | failure, lost |
| 51470550488 | 1 | `45fc7375f364b89098b018ce636ba93c058674a1` | `xcode-27:scripts` | clean |
| 51444113990 | 1 | `683d142e098fa0bbe99c6d3e239fa846c9c54276` | `xcode-27:scripts` | clean |
| 51442295201 | 1 | `6fbc8ae638096ac19c2bb28969a095346a7075d3` | `xcode-27:scripts` | clean |
| 51440441931 | 1 | `1e2f043933dd0f05aa25cf4d507428fd19bd3509` | `xcode-27:scripts` | clean |
| 51439307593 | 1 | `652ad5ef0dd0e9de7e53f26dbeca9a27a5002c75` | `xcode-27:scripts` | cancelled |
| 51432220734 | 1 | `7ee7f210ba02bb551c485436da9273959027a356` | `xcode-27:scripts` | failure, lost |
| 51394089659 | 1 | `76bc6a8a84c9ed56a2181400f1673fd187e23216` | `xcode-27:scripts` | failure, lost |
| 51200302841 | 1 | `e386cfc992f4bcd3c9551362ace16e13e7e1855a` | `xcode-27:scripts` | failure, lost |
| 51170589013 | 1 | `ca9142417e8484287a445e5e77ae782c48bff32f` | `xcode-27:scripts` | clean |
| 51161846173 | 1 | `61138d04fa02e12148998d25833bf2fe5e4a893b` | `xcode-27:scripts` | failure, lost |
| 51644788637 | 1 | `9e131de470ab7924b0c6cfc4708eba736ad07dfd` | `scripts-only` | clean |
| 51534010667 | 1 | `e02b8e2c6cee253489d6b3451659a2097ed3151d` | `scripts-only` | clean |
| 51532499013 | 1 | `5b1a18828df32bedad4fafaecb946885bfa80b64` | `scripts-only` | clean |
| 51529147567 | 1 | `31cf800ac0414d927040c50dd99c7662f89a96a2` | `scripts-only` | clean |
| 51537327979 | 1 | `6f94dd12a3746ca2953a1a1368470fa5923d6f5f` | `docs-or-tiny` | clean |
| 51536029963 | 1 | `ffcac4c22d9ac6a67f2c36cefcc663c8f151ed77` | `docs-or-tiny` | clean |
| 51523394081 | 1 | `c5316a1210cac8c4ea8def58a94bf9718aeb50ec` | `docs-or-tiny` | clean |
| 51517741128 | 1 | `038a30f172e4b23c55a7167488ff7d3689e2201c` | `docs-or-tiny` | clean |
| 51434627304 | 1 | `f79b1e89607bd0343e219aaf06c6cce136085e77` | `docs-or-tiny` | clean |
| 51161274753 | 1 | `3b8e761f5112304e6e5af8e4eec0aa16e8cb9cbd` | `docs-or-tiny` | clean |
| 51893345256 | 1 | `fc2f76b4571f723cbd249659decab7708f74d934` | `main:daemon-ci` | clean |
| 51892784086 | 1 | `75337b3ad11ca536d8540c2e40eb603645a1b5f6` | `main:daemon-ci` | cancelled |
| 51663278029 | 1 | `787b45a8212a24c14f84de845587625c25d98a82` | `main:daemon-ci` | clean |
| 51644711942 | 1 | `a20de71c0193cf9f3844c0ae862fe88f22bade52` | `main:daemon-ci` | clean |
| 51624016043 | 1 | `64878ad94cb7df7dd5eb08a7feb3dc33b79d769e` | `main:daemon-ci` | clean |
| 51620441804 | 1 | `150d896ceaa561c416c8fe5c5adce80f3f2c3e8f` | `main:daemon-ci` | clean |
| 51619516523 | 1 | `b891fbb46a22eb19bb0a76881e589849ffe24470` | `main:daemon-ci` | cancelled |
| 51537201056 | 1 | `725912bef61e612c126a799c5ebcdf6dac3a96c9` | `main:daemon-ci` | clean |
| 51535151240 | 1 | `c95b83bd9e56627b35b535fa620bcaa43005b633` | `main:daemon-ci` | cancelled |
| 51534357396 | 1 | `b8460c17910fdb76aea787d96a35058fdf8d59ac` | `main:daemon-ci` | cancelled |
| 51527537318 | 1 | `ffc2c7792cf4aa775f5bd5f74d3e53fa345a2ffd` | `main:daemon-ci` | clean |
| 51525872320 | 1 | `1efb0231dda8022a5a6301f077bb37014a414f40` | `main:daemon-ci` | cancelled |
| 51523296904 | 1 | `b4acb85fa2e3b13d93ed5ff70b2609de1ad07cb4` | `main:daemon-ci` | cancelled |
| 51522381003 | 1 | `73aafca6c8cf69c7e302e14f15f60ab7961f0180` | `main:daemon-ci` | cancelled |
| 51521303055 | 1 | `f89c4450ae6bbc2462db6aba39e5107a14b9b84c` | `main:daemon-ci` | cancelled |
| 51519726512 | 1 | `6caa644caf6af6177c6edd87ab42c88e3223d83a` | `main:daemon-ci` | cancelled |
| 51518704319 | 1 | `833404c8943e12e84311a6a60dacb8a9a533df98` | `main:daemon-ci` | cancelled |
| 51517679832 | 1 | `2db4e1ee30b79a1c10681d3d07d6ccfca73c1555` | `main:daemon-ci` | cancelled |
| 51516756266 | 1 | `88656d491d778676d051c2b1b2f3cb47818bfe46` | `main:daemon-ci` | cancelled |
| 51516041205 | 1 | `2bedbb2ec38043bd6aa94caabea6c68d60df283d` | `main:daemon-ci` | cancelled |
| 51515245317 | 1 | `b5831c8b28544cc42cf565ee0043288ddd76eb6b` | `main:daemon-ci` | cancelled |
| 51514477528 | 1 | `260f1cadd5c49aa64864aa9b235181d76b697784` | `main:daemon-ci` | cancelled |
| 51513760991 | 1 | `53462ce63e696dbef1b12ea5250518bc932442b2` | `main:daemon-ci` | cancelled |
| 51457714549 | 1 | `7f5c7f1199f9902654abfd038ec3449b23bf8d96` | `main:daemon-ci` | clean |
| 51456762307 | 1 | `fb1e4e12ab6cc6b3708342417075fedb4eb10f4d` | `main:daemon-ci` | cancelled |
| 51443683612 | 1 | `f2296dfd29c428cc52e80a838c5c4ab414ceeb0e` | `main:daemon-ci` | clean |
| 51442519465 | 1 | `4cd68d682fb11e6e349c75a3a632bc6b8c0d7ed5` | `main:daemon-ci` | cancelled |
| 51413612447 | 1 | `e3800c1de07677e5233ddb82e0b35ba90fcf9ad5` | `main:daemon-ci` | clean |
| 51396034390 | 1 | `05ff86bb9d6dd54e48c5989311cc6d0921f7c5bc` | `main:daemon-ci` | clean |
| 51366402799 | 1 | `12825766478df6000ffb22218e4858af2fde52f7` | `main:daemon-ci` | clean |
| 51362167483 | 1 | `4207bae2e94dc3682ce57b091d0610038188724a` | `main:daemon-ci` | cancelled |
| 50644654860 | 1 | `0c24a3a7d1fae6383f45c47cccd400a143a0446c` | `main:daemon-ci` | failure |
| 50561998300 | 1 | `1aef3c3bb7597e7fc4dfdbdddcf96bb79b0bc4b2` | `main:daemon-ci` | clean |
| 50561490070 | 1 | `e205527acc315bfa78e22daeaa049bfe35c05710` | `main:daemon-ci` | cancelled |
| 51644711926 | 1 | `a20de71c0193cf9f3844c0ae862fe88f22bade52` | `main:app-ci` | clean |
| 51624016037 | 1 | `64878ad94cb7df7dd5eb08a7feb3dc33b79d769e` | `main:app-ci` | clean |
| 51621395057 | 1 | `af55ca36d05a2a3907fe0169ab008aa89425190b` | `main:app-ci` | clean |
| 51619516503 | 1 | `b891fbb46a22eb19bb0a76881e589849ffe24470` | `main:app-ci` | clean |
| 51536213166 | 1 | `985b340afc17cd4dc0b9195be9ef7f9897112c74` | `main:app-ci` | clean |
| 51527537349 | 1 | `ffc2c7792cf4aa775f5bd5f74d3e53fa345a2ffd` | `main:app-ci` | clean |
| 51525872292 | 1 | `1efb0231dda8022a5a6301f077bb37014a414f40` | `main:app-ci` | clean |
| 51519726381 | 1 | `6caa644caf6af6177c6edd87ab42c88e3223d83a` | `main:app-ci` | clean |
| 51456070939 | 1 | `84e4a7a54262c8e5fa10f681f2f6156d1adde3fb` | `main:app-ci` | clean |
| 51452574284 | 1 | `5c19add45803385c7fcc9e5f5e98d5258038ca9e` | `main:app-ci` | clean |
| 51413612148 | 1 | `e3800c1de07677e5233ddb82e0b35ba90fcf9ad5` | `main:app-ci` | clean |
| 51388623503 | 1 | `87e8af8ba4d8a308a01d36c4587d7dc3a130b471` | `main:app-ci` | clean |
| 50561490039 | 1 | `e205527acc315bfa78e22daeaa049bfe35c05710` | `main:app-ci` | clean |
| 51645627506 | 1 | `92f92f21d4d1983db0928ef55206bcc6e07903da` | `main:scripts-ci` | clean |
| 51644711929 | 1 | `a20de71c0193cf9f3844c0ae862fe88f22bade52` | `main:scripts-ci` | clean |
| 51624015891 | 1 | `64878ad94cb7df7dd5eb08a7feb3dc33b79d769e` | `main:scripts-ci` | clean |
| 51621394681 | 1 | `af55ca36d05a2a3907fe0169ab008aa89425190b` | `main:scripts-ci` | clean |
| 51620441748 | 1 | `150d896ceaa561c416c8fe5c5adce80f3f2c3e8f` | `main:scripts-ci` | clean |
| 51619516427 | 1 | `b891fbb46a22eb19bb0a76881e589849ffe24470` | `main:scripts-ci` | clean |
| 51536213170 | 1 | `985b340afc17cd4dc0b9195be9ef7f9897112c74` | `main:scripts-ci` | clean |
| 51533294250 | 1 | `c6f5ce35b73d41ab9c3a5e8008c9c42b9ab505d9` | `main:scripts-ci` | clean |
| 51527537256 | 1 | `ffc2c7792cf4aa775f5bd5f74d3e53fa345a2ffd` | `main:scripts-ci` | clean |
| 51525872395 | 1 | `1efb0231dda8022a5a6301f077bb37014a414f40` | `main:scripts-ci` | clean |
| 51524530689 | 1 | `8b98ee1c6eee6b3cb040727a7412e78ea7d64fdb` | `main:scripts-ci` | clean |
| 51523297069 | 1 | `b4acb85fa2e3b13d93ed5ff70b2609de1ad07cb4` | `main:scripts-ci` | clean |
| 51520664537 | 1 | `c7551e0eb441f3ee0bbfaee2220ad2536f4c2047` | `main:scripts-ci` | clean |
| 51513174501 | 1 | `736f8a37d0d9906fb16032f55430342a1d50ffe1` | `main:scripts-ci` | clean |
| 51453452634 | 1 | `6b45fbb7db2b827aa94cabdff0282e25a904aef8` | `main:scripts-ci` | clean |
| 51444886935 | 1 | `92bf6d689d0629f53065021b1edea50e112c789f` | `main:scripts-ci` | clean |
| 51443683462 | 1 | `f2296dfd29c428cc52e80a838c5c4ab414ceeb0e` | `main:scripts-ci` | clean |
| 51413612501 | 1 | `e3800c1de07677e5233ddb82e0b35ba90fcf9ad5` | `main:scripts-ci` | clean |
| 51405361076 | 1 | `309963a2eed3cc417ff428867dd2f0cb90abc65d` | `main:scripts-ci` | clean |
| 51367605104 | 1 | `221968857f500f94adc66f99e921bc9b84fb4e09` | `main:scripts-ci` | clean |
| 51366403145 | 1 | `12825766478df6000ffb22218e4858af2fde52f7` | `main:scripts-ci` | clean |
| 51364414378 | 1 | `feee2abd893c4c0f88d52685b8e79bf3b23d0702` | `main:scripts-ci` | clean |
| 51363309280 | 1 | `9bc5016bd3e226c7f2493ff70b451aab8827cb53` | `main:scripts-ci` | clean |
