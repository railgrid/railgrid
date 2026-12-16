import { describe, expect, it } from 'vitest'
import { formatToolLabel } from './toolLabel'

describe('formatToolLabel', () => {
  it('humanises plain tool names as before', () => {
    expect(formatToolLabel('load_skill')).toBe('Load skill')
    expect(formatToolLabel('ask_user')).toBe('Ask user')
    expect(formatToolLabel('  ')).toBe('Tool')
    expect(formatToolLabel('github__create_issue')).toBe('Github create issue')
  })

  it('drops the MCP server prefix when the tool name already starts with it', () => {
    expect(formatToolLabel('worksuite__worksuite_comment')).toBe('Worksuite comment')
    expect(formatToolLabel('worksuite__worksuite_comments_list')).toBe('Worksuite comments list')
    expect(formatToolLabel('my-docs__my_docs_search')).toBe('My docs search')
    expect(formatToolLabel('Notes__notes.create')).toBe('Notes create')
  })

  it('keeps the prefix when the tool only shares part of a word or is the server name alone', () => {
    expect(formatToolLabel('work__worksuite_comment')).toBe('Work worksuite comment')
    expect(formatToolLabel('worksuite__worksuite')).toBe('Worksuite worksuite')
    expect(formatToolLabel('mcp__worksuite__comment')).toBe('Mcp worksuite comment')
  })
})
