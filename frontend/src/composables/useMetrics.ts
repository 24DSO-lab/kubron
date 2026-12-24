// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

import { ref } from 'vue'
import type {
  MetricsStatus,
  ClusterMetricsSnapshot,
  NodeMetricSnapshot,
  PodMetricSnapshot,
  TimeSeriesDataPoint,
} from '../types/metrics'
import { callApp } from '../resources/wails'
import { errorText } from './errorText'

// Metrics Status
export function useMetricsStatus(_clusterName: string) {
  const status = ref<MetricsStatus | null>(null)
  const loading = ref(false)
  const error = ref('')

  async function fetchStatus() {
    try {
      status.value = (await callApp('GetMetricsStatus')) as unknown as MetricsStatus
    } catch (e) {
      error.value = errorText(e)
    }
  }

  async function install() {
    try {
      loading.value = true
      error.value = ''
      await callApp('InstallMetricsStack')
      await fetchStatus()
    } catch (e) {
      error.value = errorText(e)
    } finally {
      loading.value = false
    }
  }

  async function uninstall() {
    try {
      loading.value = true
      error.value = ''
      await callApp('UninstallMetricsStack')
      await fetchStatus()
    } catch (e) {
      error.value = errorText(e)
    } finally {
      loading.value = false
    }
  }

  return {
    status,
    loading,
    error,
    fetchStatus,
    install,
    uninstall,
  }
}

// Cluster Metrics
export function useClusterMetrics(_clusterName: string) {
  const snapshot = ref<ClusterMetricsSnapshot | null>(null)
  const loading = ref(false)

  async function fetch() {
    loading.value = true
    try {
      const data = await callApp('GetClusterMetricsSnapshot')
      if (data) {
        snapshot.value = data as unknown as ClusterMetricsSnapshot
      }
    } catch (e) {
      console.error('Failed to fetch cluster metrics:', e)
    } finally {
      loading.value = false
    }
  }

  return { snapshot, loading, fetch }
}

// Node Metrics: CPU в ядрах, память и диск в байтах (см. k8s.NodeMetrics в Go)
export function useNodeMetrics(_clusterName: string) {
  const metrics = ref<NodeMetricSnapshot[]>([])

  async function fetch() {
    try {
      const data = await callApp('GetNodeMetrics')
      if (Array.isArray(data)) {
        metrics.value = data.map((item) => ({
          name: (item as { name?: string }).name || '',
          cpuPercent: (item as { cpuPercent?: number }).cpuPercent || 0,
          cpuUsage: (item as { cpuUsedCores?: number }).cpuUsedCores || 0,
          cpuCapacity: (item as { cpuCores?: number }).cpuCores || 0,
          memoryPercent: (item as { memoryPercent?: number }).memoryPercent || 0,
          memoryUsage: (item as { memoryUsedBytes?: number }).memoryUsedBytes || 0,
          memoryCapacity: (item as { memoryTotalBytes?: number }).memoryTotalBytes || 0,
          diskPercent: (item as { diskPercent?: number }).diskPercent || 0,
          diskUsage: (item as { diskUsedBytes?: number }).diskUsedBytes || 0,
          diskCapacity: (item as { diskTotalBytes?: number }).diskTotalBytes || 0,
        }))
      }
    } catch (e) {
      console.error('Failed to fetch node metrics:', e)
      metrics.value = []
    }
  }

  return { metrics, fetch }
}

// Pod Metrics
export function usePodMetrics(clusterName: string, namespace: string) {
  const metrics = ref<PodMetricSnapshot[]>([])

  async function fetch() {
    try {
      const data = await callApp('GetPodMetrics', namespace ? [namespace] : [])

      // Backend currently returns only CPU as string (TotalCPU) and uses field names
      // that may not match PodMetricSnapshot exactly. Normalize here to avoid 0/undefined in UI.
      if (Array.isArray(data)) {
        metrics.value = data.map((item) => {
          const it = item as Record<string, unknown>
          return {
            name: String(it.name ?? it.Name ?? ''),
            namespace: String(it.namespace ?? it.Namespace ?? ''),
            cpuUsage: parseFloat(String(it.cpuUsage ?? it.totalCPU ?? it.TotalCPU ?? '0')) || 0,
            // Backend doesn't provide these yet; keep 0 so UI can still render charts (range queries)
            cpuPercent: parseFloat(String(it.cpuPercent ?? item.CPUPercent ?? '0')) || 0,
            memoryUsage: parseFloat(String(it.memoryUsage ?? item.MemoryUsage ?? '0')) || 0,
            memoryPercent: parseFloat(String(it.memoryPercent ?? item.MemoryPercent ?? '0')) || 0,
            memoryTotal: parseFloat(String(it.memoryTotal ?? item.MemoryTotal ?? '0')) || 0,
          }
        }) as unknown as PodMetricSnapshot[]
      } else {
        metrics.value = []
      }
    } catch (e) {
      console.error('Failed to fetch pod metrics:', e)
      metrics.value = []
    }
  }

  return { metrics, fetch }
}

// Prometheus Range Queries
export function usePrometheusRange(_clusterName: string) {
  async function queryRange(
    query: string,
    startUnix: number,
    endUnix: number,
    step: number
  ): Promise<TimeSeriesDataPoint[]> {
    try {
      const stepStr = `${step}s`
      const result = await callApp('QueryPrometheusRange', query, startUnix, endUnix, stepStr)

      if (!result || result.status !== 'success') {
        return []
      }

      // Parse Prometheus range query result
      const data = result.data as { result?: unknown } | null
      if (!data?.result || !Array.isArray(data.result) || data.result.length === 0) {
        return []
      }

      const series = data.result[0]
      if (!series.values || !Array.isArray(series.values)) {
        return []
      }

      // Convert [timestamp_string, value_string] to [timestamp_number, value_number]
      return series.values.map((point: [string, string]) => [
        parseInt(point[0], 10),
        parseFloat(point[1]),
      ])
    } catch (e) {
      console.error('Failed to query Prometheus:', e)
      return []
    }
  }

  return { queryRange }
}