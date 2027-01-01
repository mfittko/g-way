### Fixed

- Overlapping edits of a project change only their own fields, so a rename no longer restores an old provider key or undoes a deactivation (#44)
- Saving an old edit page of a project in the admin UI no longer changes the status that another administrator set (#44)
- After "Back" in the browser, the edit pages of projects and tokens show the current status, so a new status change is no longer dropped (#44)
- A project change that is saved but gets an error from the database applies to the next request of the same process (#44)
