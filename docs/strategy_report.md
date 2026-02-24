# Batching Strategy Benchmark Report

## Methodology

- **Simulator**: schedsim discrete-event simulator
- **Topology**: 2-stage pipeline (`--topo=3`)
- **Arrival process**: Poisson arrivals, exponential service (`--genType=0`)
- **Service rate**: mu=0.1 (mean service time = 10 us)
- **Duration**: 10,000,000 time units per run
- **Stage 1** (variable): batch_cost=40.0, cost_factor=1.0, cost_metric=0 (service-time based)
- **Stage 2** (fixed sink): batch_cost=0.0, cost_factor=0.5, strategy=0 (NoBatch), in_queue_cap=64

### Capacity Analysis

- **No-batch** (B=1): cost/req = batch_cost + cost_factor * service_time = 40 + 1*10 = 50 us → capacity = 1/50 = 0.02 reqs/us
- **Max-batch** (B=32): cost/req = (40 + 32*10)/32 = 360/32 = 11.25 us → capacity = 1/11.25 ≈ 0.089 reqs/us

### Lambda Sweep

0.005, 0.01, 0.015, 0.02, 0.03, 0.04, 0.05, 0.06, 0.07, 0.08 reqs/us (25%-400% of no-batch capacity; up to ~90% of max-batch capacity)

## Strategies Tested

| ID | Name | Key Parameters |
|----|------|---------------|
| 0 | NoBatch | max_batch_size=1 |
| 1 | AlwaysBatch | max_batch_size=32 |
| 2 | DownstreamFull | max_batch_size=32 |
| 3 | DownstreamThreshold | max_batch_size=32, threshold=8 |
| 4 | InputBacklog | max_batch_size=32, threshold=4 |
| 5 | Opportunistic | max_batch_size=32 |
| 6 | ProportionalPressure | max_batch_size=32, alpha=0.5 |
| 7 | Deadline | max_batch_size=32, max_wait=100.0 |
| 8 | EWMA | max_batch_size=32, alpha=0.1 |
| 9 | DrainAware | max_batch_size=32, drain_wait=50.0 |
| 10 | AdaptiveTimed | max_batch_size=32, alpha=0.1, ds_weight=0.5 |

## Results

### Average Latency (us)

| Strategy | 0.005 | 0.010 | 0.015 | 0.020 | 0.030 | 0.040 | 0.050 | 0.060 | 0.070 | 0.080 |
|----------|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|
| NoBatch | 63.6 | 80.7 | 132.7 | 9549.4 | 1676099.8 | 2491225.7 | 3008717.0 | 3326848.3 | 3573093.8 | 3754205.1 |
| AlwaysBatch | 3522.7 | 1991.2 | 1477.7 | 1218.9 | 959.0 | 830.4 | 752.6 | 703.2 | 675.3 | 694.1 |
| DownstreamFull | 63.7 | 81.2 | 133.9 | 7563.9 | 1661604.7 | 2497540.5 | 3001975.1 | 3330363.5 | 3573806.6 | 3754638.1 |
| DownstreamThreshold | 63.7 | 80.7 | 133.3 | 30790.4 | 1674321.3 | 2503250.0 | 3003546.6 | 3339298.4 | 3569327.6 | 3749554.0 |
| InputBacklog | 117.3 | 662.8 | 1228.0 | 1181.7 | 957.3 | 830.0 | 752.6 | 705.0 | 675.9 | 695.6 |
| Opportunistic | 62.0 | 70.4 | 79.0 | 88.2 | 106.7 | 129.5 | 159.5 | 202.7 | 276.1 | 427.4 |
| ProportionalPressure | 62.2 | 71.1 | 80.6 | 91.5 | 115.8 | 144.1 | 181.8 | 234.9 | 328.9 | 584.9 |
| Deadline | 155.4 | 163.4 | 175.2 | 192.1 | 236.9 | 298.9 | 386.4 | 501.3 | 598.7 | 671.9 |
| EWMA | 62.3 | 70.3 | 79.1 | 88.3 | 110.8 | 131.2 | 159.7 | 203.3 | 274.1 | 420.2 |
| DrainAware | 112.1 | 120.7 | 131.2 | 143.3 | 173.4 | 214.2 | 271.6 | 358.1 | 482.0 | 617.0 |
| AdaptiveTimed | 62.2 | 70.4 | 78.9 | 88.3 | 111.2 | 131.1 | 160.3 | 203.7 | 277.0 | 425.3 |

### P50 Latency (us)

| Strategy | 0.005 | 0.010 | 0.015 | 0.020 | 0.030 | 0.040 | 0.050 | 0.060 | 0.070 | 0.080 |
|----------|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|
| NoBatch | 55.2 | 66.9 | 103.6 | 11030.2 | 1675486.1 | 2485790.7 | 3014166.2 | 3322921.7 | 3573495.7 | 3754339.9 |
| AlwaysBatch | 3406.1 | 1942.0 | 1445.4 | 1193.1 | 942.2 | 818.0 | 743.7 | 698.3 | 672.4 | 686.0 |
| DownstreamFull | 55.3 | 67.3 | 104.6 | 6844.5 | 1667384.5 | 2499067.1 | 3000615.0 | 3328775.8 | 3572387.9 | 3754258.6 |
| DownstreamThreshold | 55.4 | 67.2 | 104.2 | 35134.5 | 1674239.1 | 2502155.4 | 3002088.3 | 3336278.3 | 3566756.1 | 3753870.8 |
| InputBacklog | 55.7 | 91.1 | 1221.9 | 1169.7 | 940.8 | 818.0 | 744.4 | 700.0 | 673.4 | 688.0 |
| Opportunistic | 54.9 | 63.1 | 73.7 | 83.8 | 101.3 | 121.5 | 148.8 | 189.3 | 257.1 | 399.7 |
| ProportionalPressure | 55.0 | 63.6 | 74.9 | 86.4 | 109.8 | 137.0 | 173.2 | 223.9 | 312.6 | 536.7 |
| Deadline | 154.5 | 161.6 | 172.0 | 188.0 | 232.0 | 291.8 | 377.4 | 495.6 | 600.1 | 664.0 |
| EWMA | 55.1 | 63.1 | 73.8 | 83.8 | 105.4 | 124.0 | 149.8 | 189.4 | 255.8 | 393.8 |
| DrainAware | 106.0 | 114.4 | 125.2 | 137.6 | 167.4 | 206.5 | 261.5 | 345.6 | 475.4 | 613.6 |
| AdaptiveTimed | 55.0 | 63.2 | 73.6 | 84.0 | 106.2 | 123.8 | 150.0 | 189.7 | 258.3 | 399.4 |

### P99 Latency (us)

| Strategy | 0.005 | 0.010 | 0.015 | 0.020 | 0.030 | 0.040 | 0.050 | 0.060 | 0.070 | 0.080 |
|----------|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|
| NoBatch | 150.3 | 233.8 | 486.6 | 20719.3 | 3320420.9 | 4930084.0 | 5947893.9 | 6593135.5 | 7074271.0 | 7429564.5 |
| AlwaysBatch | 8059.0 | 4198.8 | 2934.4 | 2296.6 | 1661.1 | 1357.8 | 1174.9 | 1049.6 | 975.8 | 1083.5 |
| DownstreamFull | 152.3 | 236.7 | 472.3 | 23274.6 | 3273168.2 | 4947368.8 | 5935609.2 | 6598320.5 | 7079666.6 | 7430858.1 |
| DownstreamThreshold | 151.8 | 231.5 | 480.6 | 62081.0 | 3320339.0 | 4956643.2 | 5951142.1 | 6613670.1 | 7066999.0 | 7422500.6 |
| InputBacklog | 2567.7 | 3739.3 | 2862.6 | 2275.0 | 1670.3 | 1361.0 | 1167.6 | 1052.0 | 977.7 | 1080.7 |
| Opportunistic | 133.4 | 153.3 | 171.5 | 191.5 | 227.0 | 283.9 | 356.9 | 457.4 | 632.1 | 944.3 |
| ProportionalPressure | 136.0 | 158.2 | 179.4 | 200.9 | 244.4 | 302.3 | 380.2 | 486.4 | 691.3 | 1435.4 |
| Deadline | 249.1 | 283.0 | 312.7 | 353.6 | 436.8 | 552.8 | 697.2 | 830.2 | 890.3 | 1065.2 |
| EWMA | 135.5 | 154.5 | 171.8 | 190.9 | 236.8 | 283.7 | 350.7 | 452.3 | 621.7 | 916.7 |
| DrainAware | 192.2 | 216.6 | 245.0 | 270.4 | 333.5 | 419.1 | 531.2 | 686.6 | 824.1 | 1019.0 |
| AdaptiveTimed | 133.6 | 153.4 | 170.6 | 189.9 | 233.6 | 280.7 | 357.0 | 452.4 | 630.4 | 911.4 |

### Throughput (reqs/us)

| Strategy | 0.005 | 0.010 | 0.015 | 0.020 | 0.030 | 0.040 | 0.050 | 0.060 | 0.070 | 0.080 |
|----------|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|--------:|
| NoBatch | 0.004982 | 0.009944 | 0.015023 | 0.019989 | 0.019975 | 0.020011 | 0.020001 | 0.020001 | 0.019993 | 0.020016 |
| AlwaysBatch | 0.005030 | 0.010010 | 0.014982 | 0.019981 | 0.030006 | 0.039958 | 0.050061 | 0.060093 | 0.070007 | 0.079952 |
| DownstreamFull | 0.004980 | 0.009941 | 0.014982 | 0.019958 | 0.019995 | 0.020002 | 0.019989 | 0.019998 | 0.020008 | 0.019997 |
| DownstreamThreshold | 0.005024 | 0.009979 | 0.014995 | 0.019977 | 0.019995 | 0.020005 | 0.020000 | 0.019998 | 0.020002 | 0.019996 |
| InputBacklog | 0.005024 | 0.010026 | 0.014976 | 0.020087 | 0.030015 | 0.039903 | 0.050093 | 0.059840 | 0.070003 | 0.080064 |
| Opportunistic | 0.005000 | 0.010048 | 0.014951 | 0.020016 | 0.029943 | 0.039954 | 0.049962 | 0.059902 | 0.070045 | 0.080018 |
| ProportionalPressure | 0.004991 | 0.010032 | 0.014985 | 0.020067 | 0.030152 | 0.040011 | 0.050090 | 0.059918 | 0.069964 | 0.080095 |
| Deadline | 0.004989 | 0.010033 | 0.014971 | 0.019965 | 0.030040 | 0.040121 | 0.050171 | 0.060004 | 0.070013 | 0.079939 |
| EWMA | 0.004980 | 0.010004 | 0.015018 | 0.019958 | 0.030061 | 0.040018 | 0.049929 | 0.059895 | 0.069899 | 0.079892 |
| DrainAware | 0.005036 | 0.009962 | 0.014932 | 0.020014 | 0.029966 | 0.039797 | 0.049991 | 0.059928 | 0.069989 | 0.079966 |
| AdaptiveTimed | 0.004992 | 0.010029 | 0.014947 | 0.020025 | 0.030022 | 0.040091 | 0.050082 | 0.059975 | 0.070119 | 0.080011 |

## Analysis

### Low Load Behavior

At low load (lambda <= 0.015), all strategies operate well below the no-batch capacity ceiling (0.02 reqs/us):

- **lambda=0.005**: Best avg latency: Opportunistic (62.0 us), Worst: AlwaysBatch (3522.7 us)
- **lambda=0.01**: Best avg latency: EWMA (70.3 us), Worst: AlwaysBatch (1991.2 us)
- **lambda=0.015**: Best avg latency: AdaptiveTimed (78.9 us), Worst: AlwaysBatch (1477.7 us)

### Medium Load Behavior

At medium load (0.02 <= lambda <= 0.04), non-batching strategies begin to saturate:

- **lambda=0.02**: Best avg latency: Opportunistic (88.2 us) (NoBatch saturated: 9549 us)
- **lambda=0.03**: Best avg latency: Opportunistic (106.7 us) (NoBatch saturated: 1676100 us)
- **lambda=0.04**: Best avg latency: Opportunistic (129.5 us) (NoBatch saturated: 2491226 us)

### High Load Behavior

At high load (lambda >= 0.05), only effective batching strategies can maintain stability:

- **lambda=0.05**: Best avg latency: Opportunistic (159.5 us), Best throughput: Deadline (0.050171 reqs/us)
- **lambda=0.06**: Best avg latency: Opportunistic (202.7 us), Best throughput: AlwaysBatch (0.060093 reqs/us)
- **lambda=0.07**: Best avg latency: EWMA (274.1 us), Best throughput: AdaptiveTimed (0.070119 reqs/us)
- **lambda=0.08**: Best avg latency: EWMA (420.2 us), Best throughput: ProportionalPressure (0.080095 reqs/us)

## Key Findings

1. **NoBatch saturates around lambda=0.02** as expected (capacity ~0.02 reqs/us with cost/req=50us).
2. **AlwaysBatch has higher latency at low load** (3522.7 us vs NoBatch 63.6 us at lambda=0.005) due to waiting for full batches when arrivals are sparse.
3. **Batching becomes beneficial around lambda=0.02** where NoBatch avg (9549.4 us) exceeds AlwaysBatch (1218.9 us).
4. **Best strategy at highest load (lambda=0.08)**: EWMA with avg latency 420.2 us.
5. **Adaptive strategies at lambda=0.07**: EWMA (274.1 us), AdaptiveTimed (277.0 us).
