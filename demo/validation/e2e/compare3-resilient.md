## resilient: applied against planned, per fault (e2e-v1-resilient, e2e-v3-resilient, demo-rec1-resilient)
| event | node | planned t | start drift v1 | start drift v3 | start drift rec1 | planned for | length drift v1 | length drift v3 | length drift rec1 |
|---|---|---|---|---|---|---|---|---|---|
| power_low | harshedge-worker | 5.981 | +0.077 | +0.046 | +0.065 | 60.000 | +0.780 | +0.693 | +0.870 |
| link_down | harshedge-worker | 26.284 | +0.080 | +0.101 | +0.120 | 4.222 | +0.055 | +0.058 | +0.067 |
| reboot | harshedge-worker3 | 32.288 | +0.189 | +0.162 | +0.226 | 12.000 | +0.135 | +0.078 | +0.143 |
| power_low | harshedge-worker3 | 46.875 | +0.046 | +0.076 | +0.071 | 60.000 | +0.077 | +0.044 | +0.069 |
| model_file_flip | harshedge-worker2 | 47.357 | +0.057 | +0.055 | +0.090 | 0.000 | - | - | - |
| model_file_flip | harshedge-worker3 | 48.620 | +0.062 | +0.064 | +0.064 | 0.000 | - | - | - |
| link_down | harshedge-worker3 | 62.085 | +0.098 | +0.095 | +0.100 | 1.076 | +0.039 | +0.046 | +0.037 |
| model_file_flip | harshedge-worker2 | 82.030 | +0.072 | +0.084 | +0.092 | 0.000 | - | - | - |
| model_published | all | 82.911 | +0.141 | +0.141 | +0.323 | 0.000 | - | - | - |
| model_file_flip | harshedge-worker3 | 83.340 | +0.037 | +0.070 | +0.050 | 0.000 | - | - | - |
| power_cut (at-risk) | harshedge-worker3 | 88.719 | +3.380 | +2.220 | +3.765 | 25.000 | +0.103 | +0.116 | +0.174 |
| power_low | harshedge-worker2 | 108.555 | +0.074 | +0.065 | +0.078 | 60.000 | +0.077 | +0.064 | +0.083 |
| link_down | harshedge-worker3 | 110.260 | +0.115 | +0.118 | +0.093 | 6.204 | +0.067 | +0.057 | +0.066 |
| model_file_flip | harshedge-worker3 | 124.632 | +0.073 | +0.060 | +0.088 | 0.000 | - | - | - |
| link_down | harshedge-worker | 148.573 | +0.123 | +0.094 | +0.119 | 19.073 | +0.069 | +0.067 | +0.074 |
| model_file_flip | harshedge-worker3 | 165.729 | +0.067 | +0.077 | +0.090 | 0.000 | - | - | - |
| link_down | harshedge-worker3 | 190.686 | +0.109 | +0.116 | +0.118 | 2.917 | +0.046 | +0.054 | +0.063 |
| power_low | harshedge-worker | 245.981 | +0.062 | +0.043 | +0.070 | 60.000 | +0.035 | +0.042 | +0.065 |
| model_file_flip | harshedge-worker3 | 265.623 | +0.070 | +0.066 | +0.108 | 0.000 | - | - | - |
| model_published | all | 282.911 | +0.280 | +0.170 | +0.190 | 0.000 | - | - | - |
| power_low | harshedge-worker3 | 286.875 | +0.076 | +0.080 | +0.079 | 60.000 | +0.077 | +0.066 | +0.070 |
| model_file_flip | harshedge-worker2 | 312.336 | +0.054 | +0.078 | +0.102 | 0.000 | - | - | - |
| model_file_flip | harshedge-worker2 | 318.779 | +0.062 | +0.062 | +0.076 | 0.000 | - | - | - |
| link_down | harshedge-worker | 335.812 | +0.110 | +0.116 | +0.107 | 8.973 | +0.057 | +0.069 | +0.066 |
| power_low | harshedge-worker2 | 348.555 | +0.066 | +0.066 | +0.071 | 60.000 | +0.074 | +0.065 | +0.083 |
| model_file_flip | harshedge-worker3 | 397.417 | +0.076 | +0.072 | +0.107 | 0.000 | - | - | - |

e2e-v1-resilient: 30 events applied, 0 skipped, 0 problems; start drift (at-risk fault left out) mean 0.091s max 0.280s; length drift mean 0.121s max 0.780s

e2e-v3-resilient: 30 events applied, 0 skipped, 0 problems; start drift (at-risk fault left out) mean 0.087s max 0.170s; length drift mean 0.108s max 0.693s

demo-rec1-resilient: 30 events applied, 0 skipped, 0 problems; start drift (at-risk fault left out) mean 0.108s max 0.323s; length drift mean 0.138s max 0.870s

## resilient: scorecard numbers
| number | e2e-v1-resilient | e2e-v3-resilient | demo-rec1-resilient | spread | spread as % of largest | spread as % of baseline items |
|---|---|---|---|---|---|---|
| baseline_items | 1080 | 1080 | 1080 | 0 | 0.0% | 0.00% |
| records_received | 1092 | 1097 | 1100 | 8 | 0.7% | 0.74% |
| update_records | 20 | 20 | 20 | 0 | 0.0% | 0.00% |
| items_delivered | 1072 | 1077 | 1080 | 8 | 0.7% | 0.74% |
| completed_pct | 99.3 | 99.7 | 100 | 0.7 | 0.7% |  |
| interruptions | 2 | 2 | 2 | 0 | 0.0% | 0.00% |
| work_redone_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| work_redone_per_interruption | 0 | 0 | 0 | 0 | 0% | 0.00% |
| recovery_median_s | 5.2 | 4.9 | 4.9 | 0.3 | 5.8% |  |
| recovery_max_s | 37.9 | 33.3 | 32.4 | 5.5 | 14.5% |  |
| recoveries_measured | 8 | 8 | 8 | 0 | 0.0% | 0.00% |
| faults_with_no_result_after | 0 | 0 | 0 | 0 | 0% | 0.00% |
| silent_error_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| silent_error_pct_of_delivered | 0 | 0 | 0 | 0 | 0% | 0.00% |
| caught_error_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| failed_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| degraded_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| unverified_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| missing_items | 8 | 3 | 0 | 8 | 100.0% | 0.74% |
| missing_lost_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| missing_not_reached_items | 8 | 3 | 0 | 8 | 100.0% | 0.74% |
| duplicate_records | 0 | 0 | 0 | 0 | 0% | 0.00% |
| unknown_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| faults.link_down | 6 | 6 | 6 | 0 | 0.0% | 0.00% |
| faults.model_file_flip | 10 | 10 | 10 | 0 | 0.0% | 0.00% |
| faults.model_published | 6 | 6 | 6 | 0 | 0.0% | 0.00% |
| faults.power_cut | 1 | 1 | 1 | 0 | 0.0% | 0.00% |
| faults.power_low | 6 | 6 | 6 | 0 | 0.0% | 0.00% |
| faults.reboot | 1 | 1 | 1 | 0 | 0.0% | 0.00% |
| deadlines.items_with_deadline | 1072 | 1077 | 1080 | 8 | 0.7% | 0.74% |
| deadlines.missed_items | 0 | 0 | 0 | 0 | 0% | 0.00% |
| deadlines.missed_items_throttled | 0 | 0 | 0 | 0 | 0% | 0.00% |
| deadlines.missed_pct | 0 | 0 | 0 | 0 | 0% |  |
| deadlines.latency_samples_throttled | 288 | 287 | 285 | 3 | 1.0% |  |
| deadlines.latency_samples_not_throttled | 784 | 790 | 795 | 11 | 1.4% |  |
| deadlines.p95_latency_ms_throttled | 11.3 | 13.4 | 12.6 | 2.1 | 15.7% |  |
| deadlines.p95_latency_ms_not_throttled | 12.8 | 12.9 | 13.7 | 0.9 | 6.6% |  |
| updates.applied | 8 | 8 | 8 | 0 | 0.0% | 0.00% |
| updates.rolled_back | 1 | 1 | 1 | 0 | 0.0% | 0.00% |
| updates.left_on_old | 0 | 0 | 0 | 0 | 0% | 0.00% |
| updates.broken | 0 | 0 | 0 | 0 | 0% | 0.00% |
| fleet_version_spread.longest_split_s | 41.385 | 28.029 | 40.076 | 13.356 | 32.3% |  |
| fleet_version_spread.longest_split_start_s | 113.097 | 120.957 | 108.877 | 12.08 | 10.0% |  |
| fleet_version_spread.outputs_with_version | 1072 | 1077 | 1080 | 8 | 0.7% | 0.74% |
| fleet_version_spread.non_latest_outputs | 154 | 165 | 153 | 12 | 7.3% | 1.11% |
| fleet_version_spread.non_latest_pct | 14.4 | 15.3 | 14.2 | 1.1 | 7.2% |  |
| coverage.phases_covered | 2 | 2 | 2 | 0 | 0.0% | 0.00% |
| coverage.covered_pct | 66.7 | 66.7 | 66.7 | 0 | 0.0% |  |
