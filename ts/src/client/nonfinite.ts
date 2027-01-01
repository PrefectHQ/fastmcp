/**
 * Throws when a call's arguments contain NaN or Infinity. `JSON.stringify` turns
 * them into null, so the tool would run with a value the caller never passed.
 */
export function assertFiniteArguments(
  toolName: string,
  args: Record<string, unknown> | undefined,
): void {
  if (!args) return
  const paths = new Map<unknown, string>([[args, '']])
  // A replacer sees what will be sent, after any toJSON() has run.
  JSON.stringify(args, function (this: unknown, key: string, value: unknown) {
    if (key === '' && value === args) return value
    const parent = paths.get(this) ?? ''
    const path = Array.isArray(this) ? `${parent}[${key}]` : parent ? `${parent}.${key}` : key
    if (typeof value === 'number' && !Number.isFinite(value)) {
      throw new TypeError(
        `Argument '${path}' of tool '${toolName}' is ${value}. JSON cannot represent NaN or Infinity.`,
      )
    }
    if (typeof value !== 'object' || value === null) return undefined
    paths.set(value, path)
    return value
  })
}
