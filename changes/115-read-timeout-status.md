### Fixed

- A provider answer that ends because the request body timed out has the metric status `broken` instead of `canceled` and counts as an error (#115)
