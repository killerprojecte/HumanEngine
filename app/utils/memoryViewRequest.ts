// Bound both the response headers and body. Scope changes may abort sooner.
export async function memoryViewRequest<T>(
  fetcher: (url: string, init: RequestInit) => Promise<Response>,
  url: string,
  controller: AbortController,
): Promise<T> {
  const timeout = setTimeout(() => controller.abort(), 10_000)
  try {
    const response = await fetcher(url, { signal: controller.signal })
    if (!response.ok) throw new Error('memory_view_unavailable')
    return (await response.json()) as T
  } finally {
    clearTimeout(timeout)
  }
}
