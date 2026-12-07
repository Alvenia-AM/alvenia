// SPDX-License-Identifier: EUPL-1.2

module.exports = (x) => (require("is-number")(x) ? "number" : "other");
