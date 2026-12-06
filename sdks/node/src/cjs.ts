/**
 * CommonJS entry. Makes all of these work:
 *   const PayMesh = require("@paymesh/node");
 *   const { PayMesh } = require("@paymesh/node");
 *   const PayMesh = require("@paymesh/node").default;
 */
import * as mod from "./index.js";

const PayMesh = Object.assign(mod.PayMesh, mod, { default: mod.PayMesh, PayMesh: mod.PayMesh });
module.exports = PayMesh;
