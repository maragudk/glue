# Diary: Let an app replace the logout handler

`setupRoutes` in `/http/routes.go` always registered the built-in `POST /logout`, which only destroys the cookie session. An app that signs users in with OAuth also needs to revoke the OAuth session when they sign out, and had no supported way to do that. The goal is an optional field on `http.NewServerOptions` through which an app supplies its own logout route.

## Step 1: Add `HTTPLogoutInjector`

**Author:** builder

### Prompt Context

**Verbatim prompt:** let's make a hook in glue to replace the logout handler, the same way we inject other middleware. Make a PR for me to review.
**Interpretation:** Add an optional `func(*Router)` field next to `HTTPRouterInjector`. When it is set, glue calls it instead of registering its own logout route; when it is nil, nothing changes. The lead's brief spelled out the requirements and the tests.
**Inferred intent:** Replace the workaround of registering `POST /logout` a second time from `HTTPRouterInjector`, which only works because the router lets the later registration win.

### What I did
Wrote four subtests in `/http/routes_internal_test.go` first, all through a server built with `NewServer`: the built-in handler without an injector, the injected handler with the user and permissions in the context, an injector that registers nothing, and middleware added in the injector. Then added `HTTPLogoutInjector` to `NewServerOptions` and the matching field to `Server` in `/http/server.go`, and the nil check in `/http/routes.go`.

The name follows `HTTPRouterInjector` and sorts right before it.

### Why
A function that takes the router matches how apps already add routes, and lets an app register the exported `http.Logout` itself if it only wants to add middleware.

### What worked
Planting the fault in both orders. With the built-in handler also registered after the injected one, three of the new subtests fail. With it registered before, only the subtest where the injector registers nothing fails (`Expected "404", but got "302"`), because the injected route overwrites the built-in one. So that subtest is the one that pins "replaced, not added".

### What didn't work
The first version passed the HTML group's router straight to the injector. The middleware subtest failed:

```
routes_internal_test.go:183: Expected "", but got "bye" (type string)
```

A `Use` call in the injector had added its middleware to every route from `HTTPRouterInjector` as well. The injector now gets a nested group, as `HTTPRouterInjector` does.

`make test` fails locally in `/email/lettermint` with `LETTERMINT_KEY is not set, set it to a sandbox project's key to send through Lettermint`. The key isn't available in this worktree; everything else passes with the containers from `make test-up`.

### What I learned
A nested chi group copies the middleware of the group it is in, so handlers in the injector still get the session, the user, and the permissions.

### What was tricky
Nothing beyond the middleware leak above.

### What warrants review
The nested group in `/http/routes.go`, and whether the doc comment on `HTTPLogoutInjector` in `/http/server.go` covers what a replacement handler has to do. Run `go test ./http -run TestServer_SetupRoutes`.

### Future work
Apps that register `POST /logout` from `HTTPRouterInjector` can move that registration to the new field. The old way still works, because that injector runs last.

## Step 2: Self-review

**Author:** builder

### Prompt Context

**Verbatim prompt:** When the work is done and committed, self-review it with the `fabrik:code-review` skill, fix what it finds, and commit the fixes.
**Interpretation:** Run the review panel on the branch, and fix the issues that hold up.
**Inferred intent:** Leave Markus with a pull request that has no avoidable problems in it.

### What I did
Ran the panel: Claude, OpenAI through codex, and a second Claude reviewer in place of Gemini. None found a serious issue. I rewrote the doc comment on `HTTPLogoutInjector` and changed the `sessionExists` test helper.

### Why
Reviewers agreed that the comment said both that the user is authenticated and that the handler gets anonymous requests, that it said the function "must" register a route while a test covers it not doing so, that it explained the field by what apps need, and that it left out details of what the built-in handler does, such as the redirect query parameter and leaving anonymous sessions alone.

### What worked
codex noticed that `sessionExists` only looked for the user ID in the session, so a handler that removed the user ID but kept the session would have passed. It now looks the token up in the session store.

### What didn't work
The Gemini reviewer failed with `RESOURCE_EXHAUSTED (code 429): Individual quota reached.`

### What I learned
Nothing new about the code.

### What was tricky
Both Claude reviewers questioned the `func(*Router)` shape, since a function that registers nothing silently leaves an app without a logout route. They suggested a plain handler that glue mounts at `POST /logout`. The shape was asked for, so I kept it, and the doc comment now says what happens.

### What warrants review
The reworded doc comment.

### Future work
None.
