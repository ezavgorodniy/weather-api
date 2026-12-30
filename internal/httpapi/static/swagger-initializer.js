// Starts Swagger UI on the document the page names. It is a file rather than an inline
// script so the page's Content Security Policy can forbid inline scripts.
window.addEventListener("load", function () {
  var container = document.getElementById("swagger-ui");
  SwaggerUIBundle({ url: container.dataset.specificationUrl, domNode: container });
});
