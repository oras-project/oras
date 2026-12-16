# Contributing

Please refer to the [ORAS Contributing guide](https://oras.land/docs/community/contributing_guide).

## PR titles

This repository uses squash merges, so the PR title becomes the commit title on `main`. PR titles must follow [Conventional Commits](https://www.conventionalcommits.org/) and are checked by the `pr-title` workflow:

```
<type>[optional scope]: <description>
```

Allowed types:

- `feat`: a new feature
- `fix`: a bug fix
- `docs`: documentation only changes
- `chore`: maintenance that does not change behavior
- `build`: changes to the build system or dependencies
- `ci`: changes to CI configuration and scripts
- `test`: adding or updating tests
- `refactor`: a code change that neither fixes a bug nor adds a feature
- `perf`: a code change that improves performance
- `style`: changes that do not affect the meaning of the code
- `revert`: reverting a previous commit
- `release`: a versioned release, titled `release: ORAS CLI vX.Y.Z`

Scope is optional, for example `fix(check): handle empty input`. For breaking changes, add `!` after the type or scope, for example `feat!: change public API`, and check the breaking-change item in the PR template.
