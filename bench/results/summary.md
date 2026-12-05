| vertices | scenario | phase | answers differ | engine | median | p95 | worst | all jobs | memory |
|---|---|---|---|---|---|---|---|---|---|
| 32,828 | allocate | single | 1 of 33 | Fluxion | 319 us | 23.6 ms | 24.1 ms | 82.95 ms | 272 MB |
| 32,828 | allocate | single | 1 of 33 | foldmatch, cold | 37 us | 104 us | 162 us | 1.42 ms | 42 MB |
| 32,828 | allocate | single | 1 of 33 | foldmatch, warm | 12 us | 15 us | 15 us | 0.40 ms | |
| 32,828 | allocate | stream | 0 of 200 | Fluxion | 272 us | 11.8 ms | 23.7 ms | 326.83 ms | 272 MB |
| 32,828 | allocate | stream | 0 of 200 | foldmatch, cold | 29 us | 161 us | 362 us | 8.91 ms | 42 MB |
| 32,828 | allocate | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 21 us | 2.44 ms | |
| 32,828 | reserve | stream | 0 of 200 | Fluxion | 277 us | 23.6 ms | 45.9 ms | 520.75 ms | 272 MB |
| 32,828 | reserve | stream | 0 of 200 | foldmatch, cold | 28 us | 88 us | 616 us | 8.31 ms | 42 MB |
| 32,828 | reserve | stream | 0 of 200 | foldmatch, warm | 12 us | 23 us | 28 us | 2.67 ms | |
| 32,828 | low | stream | 0 of 200 | Fluxion | 14.9 ms | 33.6 ms | 38.4 ms | 2580.14 ms | 272 MB |
| 32,828 | low | stream | 0 of 200 | foldmatch, cold | 26 us | 110 us | 392 us | 7.81 ms | 43 MB |
| 32,828 | low | stream | 0 of 200 | foldmatch, warm | 11 us | 22 us | 26 us | 2.50 ms | |
| 32,828 | low-reserve | stream | 0 of 200 | Fluxion | 15.2 ms | 53.5 ms | 74.7 ms | 2925.44 ms | 272 MB |
| 32,828 | low-reserve | stream | 0 of 200 | foldmatch, cold | 26 us | 84 us | 367 us | 7.31 ms | 42 MB |
| 32,828 | low-reserve | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 37 us | 2.39 ms | |
| 32,828 | high | stream | 0 of 200 | Fluxion | 15.4 ms | 33.4 ms | 36.5 ms | 2639.43 ms | 272 MB |
| 32,828 | high | stream | 0 of 200 | foldmatch, cold | 26 us | 118 us | 314 us | 7.74 ms | 43 MB |
| 32,828 | high | stream | 0 of 200 | foldmatch, warm | 11 us | 13 us | 17 us | 2.32 ms | |
| 32,828 | node-excl | stream | 0 of 200 | Fluxion | 259 us | 11.2 ms | 24.0 ms | 310.92 ms | 272 MB |
| 32,828 | node-excl | stream | 0 of 200 | foldmatch, cold | 24 us | 105 us | 350 us | 7.29 ms | 44 MB |
| 32,828 | node-excl | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 16 us | 2.43 ms | |
| 32,828 | constraints | stream | 0 of 200 | Fluxion | 280 us | 7.8 ms | 17.2 ms | 225.64 ms | 269 MB |
| 32,828 | constraints | stream | 0 of 200 | foldmatch, cold | 40 us | 142 us | 561 us | 11.11 ms | 36 MB |
| 32,828 | constraints | stream | 0 of 200 | foldmatch, warm | 14 us | 19 us | 23 us | 2.96 ms | |
| 115,196 | allocate | single | 1 of 33 | Fluxion | 386 us | 78.3 ms | 79.5 ms | 263.46 ms | 748 MB |
| 115,196 | allocate | single | 1 of 33 | foldmatch, cold | 37 us | 73 us | 138 us | 1.34 ms | 151 MB |
| 115,196 | allocate | single | 1 of 33 | foldmatch, warm | 12 us | 15 us | 16 us | 0.40 ms | |
| 115,196 | allocate | stream | 0 of 200 | Fluxion | 375 us | 47.2 ms | 81.5 ms | 1070.40 ms | 748 MB |
| 115,196 | allocate | stream | 0 of 200 | foldmatch, cold | 37 us | 101 us | 207 us | 8.69 ms | 145 MB |
| 115,196 | allocate | stream | 0 of 200 | foldmatch, warm | 11 us | 14 us | 15 us | 2.30 ms | |
| 115,196 | reserve | stream | 0 of 200 | Fluxion | 320 us | 90.8 ms | 159.0 ms | 1728.29 ms | 748 MB |
| 115,196 | reserve | stream | 0 of 200 | foldmatch, cold | 26 us | 63 us | 397 us | 6.38 ms | 151 MB |
| 115,196 | reserve | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 16 us | 2.36 ms | |
| 115,196 | low | stream | 0 of 200 | Fluxion | 71.8 ms | 146.5 ms | 153.8 ms | 12243.61 ms | 748 MB |
| 115,196 | low | stream | 0 of 200 | foldmatch, cold | 25 us | 82 us | 242 us | 6.59 ms | 145 MB |
| 115,196 | low | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 17 us | 2.40 ms | |
| 115,196 | low-reserve | stream | 0 of 200 | Fluxion | 72.3 ms | 219.1 ms | 308.6 ms | 13497.95 ms | 748 MB |
| 115,196 | low-reserve | stream | 0 of 200 | foldmatch, cold | 29 us | 155 us | 623 us | 8.77 ms | 151 MB |
| 115,196 | low-reserve | stream | 0 of 200 | foldmatch, warm | 15 us | 19 us | 27 us | 3.08 ms | |
| 115,196 | high | stream | 0 of 200 | Fluxion | 72.8 ms | 147.0 ms | 156.1 ms | 12332.98 ms | 748 MB |
| 115,196 | high | stream | 0 of 200 | foldmatch, cold | 24 us | 92 us | 275 us | 6.21 ms | 151 MB |
| 115,196 | high | stream | 0 of 200 | foldmatch, warm | 11 us | 14 us | 17 us | 2.34 ms | |
| 115,196 | node-excl | stream | 0 of 200 | Fluxion | 433 us | 45.9 ms | 79.6 ms | 1039.82 ms | 748 MB |
| 115,196 | node-excl | stream | 0 of 200 | foldmatch, cold | 26 us | 90 us | 241 us | 7.11 ms | 145 MB |
| 115,196 | node-excl | stream | 0 of 200 | foldmatch, warm | 12 us | 15 us | 17 us | 2.49 ms | |
| 115,196 | constraints | stream | 0 of 200 | Fluxion | 408 us | 27.6 ms | 58.3 ms | 718.40 ms | 737 MB |
| 115,196 | constraints | stream | 0 of 200 | foldmatch, cold | 37 us | 109 us | 559 us | 9.30 ms | 127 MB |
| 115,196 | constraints | stream | 0 of 200 | foldmatch, warm | 14 us | 19 us | 22 us | 2.87 ms | |
| 419,268 | allocate | single | 1 of 33 | Fluxion | 1.0 ms | 287.7 ms | 288.6 ms | 995.69 ms | 2691 MB |
| 419,268 | allocate | single | 1 of 33 | foldmatch, cold | 38 us | 76 us | 153 us | 1.40 ms | 520 MB |
| 419,268 | allocate | single | 1 of 33 | foldmatch, warm | 12 us | 14 us | 16 us | 0.40 ms | |
| 419,268 | allocate | stream | 0 of 200 | Fluxion | 370 us | 171.6 ms | 289.0 ms | 3643.55 ms | 2691 MB |
| 419,268 | allocate | stream | 0 of 200 | foldmatch, cold | 25 us | 48 us | 172 us | 5.69 ms | 520 MB |
| 419,268 | allocate | stream | 0 of 200 | foldmatch, warm | 13 us | 16 us | 18 us | 2.62 ms | |
| 419,268 | reserve | stream | 0 of 200 | Fluxion | 364 us | 342.7 ms | 577.7 ms | 6100.52 ms | 2692 MB |
| 419,268 | reserve | stream | 0 of 200 | foldmatch, cold | 25 us | 47 us | 165 us | 5.50 ms | 520 MB |
| 419,268 | reserve | stream | 0 of 200 | foldmatch, warm | 13 us | 15 us | 18 us | 2.54 ms | |
| 419,268 | low | stream | 0 of 200 | Fluxion | 290.9 ms | 561.0 ms | 594.6 ms | 49074.42 ms | 2692 MB |
| 419,268 | low | stream | 0 of 200 | foldmatch, cold | 26 us | 49 us | 161 us | 5.56 ms | 520 MB |
| 419,268 | low | stream | 0 of 200 | foldmatch, warm | 11 us | 13 us | 18 us | 2.34 ms | |
| 419,268 | low-reserve | stream | 0 of 200 | Fluxion | 292.8 ms | 840.0 ms | 1207.2 ms | 53918.11 ms | 2692 MB |
| 419,268 | low-reserve | stream | 0 of 200 | foldmatch, cold | 26 us | 55 us | 167 us | 5.94 ms | 520 MB |
| 419,268 | low-reserve | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 16 us | 2.46 ms | |
| 419,268 | high | stream | 0 of 200 | Fluxion | 294.2 ms | 568.0 ms | 578.8 ms | 49599.60 ms | 2692 MB |
| 419,268 | high | stream | 0 of 200 | foldmatch, cold | 28 us | 58 us | 193 us | 6.39 ms | 519 MB |
| 419,268 | high | stream | 0 of 200 | foldmatch, warm | 12 us | 14 us | 17 us | 2.42 ms | |
| 419,268 | node-excl | stream | 0 of 200 | Fluxion | 649 us | 173.0 ms | 297.3 ms | 3682.04 ms | 2692 MB |
| 419,268 | node-excl | stream | 0 of 200 | foldmatch, cold | 33 us | 84 us | 184 us | 8.13 ms | 520 MB |
| 419,268 | node-excl | stream | 0 of 200 | foldmatch, warm | 12 us | 15 us | 17 us | 2.54 ms | |
| 419,268 | constraints | stream | 0 of 200 | Fluxion | 643 us | 105.6 ms | 212.3 ms | 2567.57 ms | 2653 MB |
| 419,268 | constraints | stream | 0 of 200 | foldmatch, cold | 36 us | 70 us | 169 us | 8.06 ms | 420 MB |
| 419,268 | constraints | stream | 0 of 200 | foldmatch, warm | 16 us | 21 us | 23 us | 3.23 ms | |
