// The address of the list keeps its filter and page, so the server can open the same list again.
function revokeToken(tokenId, projectName) {
    if (confirm('Are you sure you want to revoke token ' + tokenId + ' of project "' + projectName + '"? The token stops working. You can reactivate it until it expires.')) {
        var form = document.createElement('form');
        form.method = 'POST';
        form.action = '/tokens/' + tokenId + window.location.search;
        var methodInput = document.createElement('input');
        methodInput.type = 'hidden';
        methodInput.name = '_method';
        methodInput.value = 'DELETE';
        form.appendChild(methodInput);
        document.body.appendChild(form);
        form.submit();
    }
}

function reactivateToken(tokenId, projectName) {
    if (confirm('Are you sure you want to reactivate token ' + tokenId + ' of project "' + projectName + '"? This will make the token active again.')) {
        var form = document.createElement('form');
        form.method = 'POST';
        form.action = '/tokens/' + tokenId;
        var methodInput = document.createElement('input');
        methodInput.type = 'hidden';
        methodInput.name = '_method';
        methodInput.value = 'PUT';
        form.appendChild(methodInput);
        var isActiveInput = document.createElement('input');
        isActiveInput.type = 'hidden';
        isActiveInput.name = 'is_active';
        isActiveInput.value = 'true';
        form.appendChild(isActiveInput);
        document.body.appendChild(form);
        form.submit();
    }
}

function bulkRevokeTokens(projectId, projectName) {
    if (confirm('Are you sure you want to revoke ALL tokens for project "' + projectName + '"? The tokens stop working. You can reactivate each token until it expires.')) {
        var form = document.createElement('form');
        form.method = 'POST';
        form.action = '/projects/' + projectId + '/revoke-tokens';
        document.body.appendChild(form);
        form.submit();
    }
}
