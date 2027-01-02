### Fixed

- The admin UI confirms each saved, created or revoked project and token, and a revocation opens the same filtered tokens list again (#24)
- If the Management API does not answer, the admin UI always shows a page, and it says when a change can be complete (#24)
- Error pages of the admin UI name the reason and no longer show the internal address of the Management API (#24)
- The admin login no longer calls a token invalid when the Management API does not answer (#24)
- Messages in the admin UI no longer disappear after 5 seconds (#24)
- The submit button of an admin form works again after "Back" in the browser (#24)
- The admin UI shows an error if a redirect of `ADMIN_UI_API_BASE_URL` drops a change. Until now it could show a token as revoked that still worked (#24)
