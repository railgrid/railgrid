// What the create page decides before it calls create-project-stream.

const MAX_NAME_WORDS = 5
const MAX_NAME_LENGTH = 60
const FILLER = new Set(['a', 'an', 'the', 'build', 'create', 'make', 'me', 'please', 'i', 'want', 'to', 'need', 'that', 'which', 'for', 'with', 'app', 'an'])

// suggestProjectName is a display name from a request, the review's default:
// its first meaningful words, title-cased. v1 had the `plan` verb's model
// propose it; v2 does not serve `plan`, and the person edits it anyway.
export function suggestProjectName(prompt: string): string {
  const words = prompt
    .replace(/[^\p{L}\p{N}\s-]+/gu, ' ')
    .split(/\s+/)
    .map((word) => word.trim())
    .filter(Boolean)
  const meaningful = words.filter((word) => !FILLER.has(word.toLowerCase()))
  const chosen = (meaningful.length ? meaningful : words).slice(0, MAX_NAME_WORDS)
  const name = chosen.map((word) => word.charAt(0).toUpperCase() + word.slice(1)).join(' ').trim()
  if (!name) return 'New project'
  return name.length > MAX_NAME_LENGTH ? name.slice(0, MAX_NAME_LENGTH).trimEnd() : name
}

// The creation steps v1 showed while a project was made, in order. The
// stream reports its own messages; these are what the page shows before the
// first arrives.
export const CREATION_PENDING_MESSAGE = 'Creating project…'
