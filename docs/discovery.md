# Function discovery and stubs

Each upstream tool becomes one function. Its name is the tool name in lower case with every
character outside `[a-z0-9_]` turned into `_` (and `listIssues` into `list_issues`). A name that
is a keyword or builtin in TypeScript, JavaScript or Python gets `_tool` added (`print` becomes
`print_tool`), and two tools that end up with the same name get `_2`, `_3` and so on. The result
depends only on the set of tool names, never on the order the upstream listed them, and a tool
whose name is already clean keeps it when other tools arrive.

- **search(query, limit, language)** returns one-line signatures, best match first. A match in the
  function or tool name outranks a match in the description. `limit` defaults to 10 and is capped
  at 25. A hit shows `-> return shape` after the
  arguments when the upstream's output schema or a hint declares one, because a model often writes
  its script from the search hit alone.
- **describe(names, language)** returns the full stub of up to 10 functions, and a line for each
  unknown name with close suggestions.

Stubs come in three languages. TypeScript gets an `interface` for the arguments and, when the tool
declares an output schema, for the result, then a `declare function`. JavaScript gets the same
types in a JSDoc comment. Python gets a keyword-only `async def`, called as
`await list_items(status="open")`. Objects nested more than three levels deep, unions
that are too long and anything the schema leaves open become a generic type; a schema the stub
cannot read never causes an error. Properties are listed required first, then optional, each
group in name order.

A script receives each result as a value: the upstream's structured content when it sends some,
otherwise its text parsed as JSON when that parses, otherwise the text. A tool that reports an
error becomes an exception the script can catch, carrying the upstream's message. Every call also
gets a result id such as `tools/list_issues#3`; it appears as `origin` in the call
summary and is never part of the value the script sees.

Each function also carries a `class` (`read`, `write`, `private`, `outward`). Today only `read`
and `write` are assigned. By default the [function policy](configuration.md#choosing-functions-a-model-can-use)
shows only tools marked read-only by their server, excluding tools also marked destructive.
The operator can also use `policy.reads` to make a function a read unless its server marks it destructive.
Pneumatube trusts those marks and cannot verify them. Give it read-only credentials for your tool
servers. See [Hints](hints.md) to describe return shapes that upstreams leave open.
