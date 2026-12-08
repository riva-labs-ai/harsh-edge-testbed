## naive: applied against planned, per fault (e2e-v1-naive, e2e-v3-naive, demo-rec1-naive)
| event | node | planned t | start drift v1 | start drift v3 | start drift rec1 | planned for | length drift v1 | length drift v3 | length drift rec1 |
|---|---|---|---|---|---|---|---|---|---|
| power_low | harshedge-worker | 5.981 | +0.064 | +0.052 | +0.076 | 60.000 | +0.711 | +0.891 | +0.892 |
| link_down | harshedge-worker | 26.284 | +0.109 | +0.117 | +0.112 | 4.222 | +0.066 | +0.065 | +0.062 |
| reboot | harshedge-worker3 | 32.288 | +0.172 | +0.254 | +0.247 | 12.000 | +0.127 | +0.161 | +0.161 |
| power_low | harshedge-worker3 | 46.875 | +0.055 | +0.055 | +0.079 | 60.000 | +0.058 | +0.060 | +0.071 |
| model_file_flip | harshedge-worker2 | 47.357 | +0.114 | +0.060 | +0.076 | 0.000 | - | - | - |
| model_file_flip | harshedge-worker3 | 48.620 | +0.047 | +0.083 | +0.071 | 0.000 | - | - | - |
| link_down | harshedge-worker3 | 62.085 | +0.123 | +0.115 | +0.123 | 1.076 | +0.037 | +0.041 | +0.056 |
| model_file_flip | harshedge-worker2 | 82.030 | +0.061 | +0.066 | +0.110 | 0.000 | - | - | - |
| model_published | all | 82.911 | +0.144 | +0.136 | +0.163 | 0.000 | - | - | - |
| model_file_flip | harshedge-worker3 | 83.340 | +0.072 | +0.072 | +0.056 | 0.000 | - | - | - |
| power_cut (at-risk) | harshedge-worker3 | 88.719 | +6.260 | +6.565 | +6.605 | 25.000 | +0.119 | +0.121 | +0.162 |
| power_low | harshedge-worker2 | 108.555 | +0.043 | +0.049 | +0.077 | 60.000 | +0.074 | +0.072 | +0.071 |
| link_down | harshedge-worker3 | 110.260 | +0.121 | +0.107 | +0.112 | 6.204 | +0.053 | +0.041 | +0.068 |
| model_file_flip | harshedge-worker3 | 124.632 | +0.048 | +0.046 | +0.066 | 0.000 | - | - | - |
| link_down | harshedge-worker | 148.573 | +0.110 | +0.116 | +0.114 | 19.073 | +0.066 | +0.068 | +0.071 |
| model_file_flip | harshedge-worker3 | 165.729 | +0.059 | +0.080 | +0.122 | 0.000 | - | - | - |
| link_down | harshedge-worker3 | 190.686 | +0.102 | +0.124 | +0.115 | 2.917 | +0.063 | +0.058 | +0.067 |
| power_low | harshedge-worker | 245.981 | +0.054 | +0.064 | +0.077 | 60.000 | +0.054 | +0.074 | +0.075 |
| model_file_flip | harshedge-worker3 | 265.623 | +0.051 | +0.075 | +0.091 | 0.000 | - | - | - |
| model_published | all | 282.911 | +0.135 | +0.166 | +0.194 | 0.000 | - | - | - |
| power_low | harshedge-worker3 | 286.875 | +0.077 | +0.082 | +0.080 | 60.000 | +0.067 | +0.059 | +0.067 |
| model_file_flip | harshedge-worker2 | 312.336 | +0.065 | +0.062 | +0.085 | 0.000 | - | - | - |
| model_file_flip | harshedge-worker2 | 318.779 | +0.078 | +0.072 | +0.094 | 0.000 | - | - | - |
| link_down | harshedge-worker | 335.812 | +0.117 | +0.121 | +0.105 | 8.973 | +0.059 | +0.059 | +0.068 |
| power_low | harshedge-worker2 | 348.555 | +0.066 | +0.050 | +0.073 | 60.000 | +0.077 | +0.076 | +0.081 |
| model_file_flip | harshedge-worker3 | 397.417 | +0.082 | +0.075 | +0.107 | 0.000 | - | - | - |

e2e-v1-naive: 30 events applied, 0 skipped, 0 problems; start drift (at-risk fault left out) mean 0.087s max 0.172s; length drift mean 0.116s max 0.711s

e2e-v3-naive: 30 events applied, 0 skipped, 0 problems; start drift (at-risk fault left out) mean 0.092s max 0.254s; length drift mean 0.132s max 0.891s

demo-rec1-naive: 30 events applied, 0 skipped, 0 problems; start drift (at-risk fault left out) mean 0.105s max 0.247s; length drift mean 0.141s max 0.892s

## naive: scorecard numbers
| number | e2e-v1-naive | e2e-v3-naive | demo-rec1-naive | spread | spread as % of largest | spread as % of baseline items |
|---|---|---|---|---|---|---|
| baseline_items | 1080 | 1080 | 1080 | 0 | 0.0% | 0.00% |
| records_received | 1106 | 1107 | 1111 | 5 | 0.5% | 0.46% |
| update_records | 18 | 18 | 18 | 0 | 0.0% | 0.00% |
| items_delivered | 1011 | 1011 | 1011 | 0 | 0.0% | 0.00% |
| completed_pct | 93.6 | 93.6 | 93.6 | 0 | 0.0% |  |
| interruptions | 2 | 2 | 2 | 0 | 0.0% | 0.00% |
| work_redone_items | 77 | 78 | 81 | 4 | 4.9% | 0.37% |
| work_redone_per_interruption | 38.5 | 39 | 40.5 | 2 | 4.9% |  |
| recovery_median_s | 7.7 | 6.8 | 7.5 | 0.9 | 11.7% |  |
| recovery_max_s | 193.3 | 193.6 | 192.6 | 1 | 0.5% |  |
| recoveries_measured | 8 | 8 | 8 | 0 | 0.0% | 0.00% |
| faults_with_no_result_after | 0 | 0 | 0 | 0 | 0% | 0.00% |
| silent_error_items | 156 | 156 | 155 | 1 | 0.6% | 0.09% |
| silent_error_pct_of_delivered | 15.4 | 15.4 | 15.3 | 0.1 | 0.6% |  |
| caught_error_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| failed_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| degraded_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| unverified_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| missing_items | 69 | 69 | 69 | 0 | 0.0% | 0.00% |
| missing_lost_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| missing_not_reached_items | 69 | 69 | 69 | 0 | 0.0% | 0.00% |
| duplicate_records | 0 | 0 | 1 | 1 | 100.0% | 0.09% |
| unknown_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| faults.link_down | 6 | 6 | 6 | 0 | 0.0% | 0.00% |
| faults.model_file_flip | 10 | 10 | 10 | 0 | 0.0% | 0.00% |
| faults.model_published | 6 | 6 | 6 | 0 | 0.0% | 0.00% |
| faults.power_cut | 1 | 1 | 1 | 0 | 0.0% | 0.00% |
| faults.power_low | 6 | 6 | 6 | 0 | 0.0% | 0.00% |
| faults.reboot | 1 | 1 | 1 | 0 | 0.0% | 0.00% |
| wrong_by_cause.model_corrupted | 156 | 156 | 155 | 1 | 0.6% | 0.09% |
| deadlines.items_with_deadline | 1011 | 1011 | 1011 | 0 | 0.0% | 0.00% |
| deadlines.missed_items | 186 | 178 | 184 | 8 | 4.3% | 0.74% |
| deadlines.missed_items_throttled | 91 | 87 | 88 | 4 | 4.4% | 0.37% |
| deadlines.missed_pct | 18.4 | 17.6 | 18.2 | 0.8 | 4.3% |  |
| deadlines.latency_samples_throttled | 302 | 304 | 301 | 3 | 1.0% |  |
| deadlines.latency_samples_not_throttled | 786 | 785 | 791 | 6 | 0.8% |  |
| deadlines.p95_latency_ms_throttled | 21682.9 | 20785.6 | 22582.1 | 1796.5 | 8.0% |  |
| deadlines.p95_latency_ms_not_throttled | 11528.1 | 10587.1 | 10805.8 | 941 | 8.2% |  |
| updates.applied | 7 | 8 | 8 | 1 | 12.5% | 0.09% |
| updates.rolled_back | 1 | 0 | 0 | 1 | 100.0% | 0.09% |
| updates.left_on_old | 0 | 0 | 0 | 0 | 0% | 0.00% |
| updates.broken | 1 | 1 | 1 | 0 | 0.0% | 0.00% |
| fleet_version_spread.longest_split_s | 13.883 | 19.365 | 20.735 | 6.852 | 33.0% |  |
| fleet_version_spread.longest_split_start_s | 115.566 | 110.439 | 109.131 | 6.435 | 5.6% |  |
| fleet_version_spread.outputs_with_version | 1088 | 1089 | 1092 | 4 | 0.4% | 0.37% |
| fleet_version_spread.non_latest_outputs | 15 | 17 | 21 | 6 | 28.6% | 0.56% |
| fleet_version_spread.non_latest_pct | 1.4 | 1.6 | 1.9 | 0.5 | 26.3% |  |
| coverage.phases_covered | 2 | 2 | 2 | 0 | 0.0% | 0.00% |
| coverage.covered_pct | 66.7 | 66.7 | 66.7 | 0 | 0.0% |  |
